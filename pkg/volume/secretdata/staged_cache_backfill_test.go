// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// staged_cache_backfill_test.go 锁定 Important-1 的回归：secretdata 的密文交付必须经
// `sync.StagedPathReuse`（能力接口）而不是「把 staged 路径塞进 `inner.WriteFile` 的 ctx」。
//
// 真实链（`secretdata → PrefixFS → CachedFS → baidupcs`）上两者的差别是数据路径性的：
//   - ctx 通道：CachedFS.WriteFile 把 tee 交给 baidupcs，baidupcs 见 ctx 有 staged 直接
//     `PutFromStagedPath`、**不读 tee** ⇒ 缓存中间文件永不完整 ⇒ 写穿回填永不发生，且
//     settle 判「远端成功 + 本地不完整」⇒ `invalidateObject` 强清旧条目（每次写多一次强清）；
//   - 能力接口：CachedFS 先把 staged 内容 `copyStagedInto` 回填再委托内层 ⇒ 两侧都成立。
//
// 用例以「ctx 优先消费」的假后端忠实模拟 baidupcs，断言缓存条目真的被回填且内容正确。

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// ctxPrefBackend 是「见 ctx 有 staged 路径就优先消费它」的内存后端（baidupcs StorageFS 的
// 忠实模型），并实现 `StagedPathReuse`（真实后端也有这一能力入口）。
type ctxPrefBackend struct {
	mu     sync.Mutex
	files  map[string][]byte
	ctxUse []string
	staged []string
}

func newCtxPrefBackend() *ctxPrefBackend {
	return &ctxPrefBackend{files: map[string][]byte{}}
}

func (b *ctxPrefBackend) ListDir(context.Context, string) ([]syncpkg.Entry, error) { return nil, nil }

func (b *ctxPrefBackend) Stat(_ context.Context, p string) (*syncpkg.Entry, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	v, ok := b.files[p]
	if !ok {
		return nil, nil
	}
	return &syncpkg.Entry{Name: filepath.Base(p), Path: p, Size: int64(len(v))}, nil
}

func (b *ctxPrefBackend) OpenRead(_ context.Context, p string) (io.ReadCloser, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	v, ok := b.files[p]
	if !ok {
		return nil, os.ErrNotExist
	}
	return io.NopCloser(bytes.NewReader(v)), nil
}

func (b *ctxPrefBackend) WriteFile(ctx context.Context, _ syncpkg.LogicalKey, p string, r io.Reader, _ int64, _ int64) error {
	if staged, ok := syncpkg.StagedLocalPathFrom(ctx); ok {
		b.mu.Lock()
		b.ctxUse = append(b.ctxUse, p+" <- "+staged)
		b.mu.Unlock()
		v, err := os.ReadFile(staged)
		if err != nil {
			return err
		}
		b.mu.Lock()
		b.files[p] = v
		b.mu.Unlock()
		return nil
	}
	v, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	b.mu.Lock()
	b.files[p] = v
	b.mu.Unlock()
	return nil
}

func (b *ctxPrefBackend) Rename(_ context.Context, from, to string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.files[to] = b.files[from]
	delete(b.files, from)
	return nil
}

func (b *ctxPrefBackend) Delete(_ context.Context, p string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.files, p)
	return nil
}

func (b *ctxPrefBackend) MakeDir(context.Context, string) error { return nil }

func (b *ctxPrefBackend) WriteFromStagedPath(_ context.Context, relPath, stagedPath string, _ int64, _ int64) error {
	v, err := os.ReadFile(stagedPath)
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.staged = append(b.staged, relPath)
	b.files[relPath] = v
	return nil
}

var (
	_ syncpkg.FS              = (*ctxPrefBackend)(nil)
	_ syncpkg.StagedPathReuse = (*ctxPrefBackend)(nil)
)

// newBackfillChain 构造 `secretdata → PrefixFS → CachedFS → ctxPrefBackend` 的真实层序
// （与嵌套 target 的生产形态一致：密文前缀是 user 桶子路径）。
func newBackfillChain(t *testing.T) (*SecretdataFS, *cache.Pool, *ctxPrefBackend) {
	t.Helper()
	backend := newCtxPrefBackend()
	store, err := cache.OpenStore(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	pool, err := cache.Open(cache.Config{
		Storages:      []cache.Storage{{Index: 0, Root: t.TempDir(), MaxBytes: 8 << 20}},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: 8 << 20,
		Volumes:       []string{"base"},
	})
	if err != nil {
		t.Fatalf("Open pool: %v", err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	policy, err := cache.NewPolicy(cache.PolicyConfig{DefaultAction: cache.ActionCache}, cache.BuiltinContext{
		// 与生产同形：密文前缀（user 桶子路径）放行整棵密文子树。
		AllowPrivatePrefixes: []string{"alice/user/docs"},
	})
	if err != nil {
		t.Fatalf("NewPolicy: %v", err)
	}
	cfs, err := cache.NewCachedFS(backend, pool, cache.FSOptions{
		Volume: "base",
		Policy: policy,
		Entry:  cache.EntryContext{Private: true},
	})
	if err != nil {
		t.Fatalf("NewCachedFS: %v", err)
	}
	inner := syncpkg.NewPrefixFS(cfs, "alice/user/docs/")
	sfs, err := NewFS(inner, Options{
		Secret:    []byte("test-secret-key-000"),
		Algorithm: testAlgo,
		Block:     shardseal.BlockPolicy{Min: 16 << 10, Max: 16 << 10},
		TempDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	return sfs, pool, backend
}

// TestStagedDelivery_BackfillsCacheThroughCachedFS 流式路径（可 seek 源）与内存路径都必须
// 经能力接口交付，缓存条目被回填且内容等于落盘密文。
func TestStagedDelivery_BackfillsCacheThroughCachedFS(t *testing.T) {
	t.Parallel()
	sfs, pool, backend := newBackfillChain(t)
	content := bytes.Repeat([]byte("plaintext-payload-"), 4096) // 多分块

	// ① 内存/流式均可：WriteFromStagedPath 走流式写内核；WriteFile（非 seek 源）走内存写内核。
	staged := filepath.Join(t.TempDir(), "src.bin")
	if err := os.WriteFile(staged, content, 0o600); err != nil {
		t.Fatalf("写源: %v", err)
	}
	if werr := sfs.WriteFromStagedPath(context.Background(), "a.bin", staged, int64(len(content)), 0); werr != nil {
		t.Fatalf("WriteFromStagedPath: %v", werr)
	}
	if werr := sfs.WriteFile(context.Background(), syncpkg.LogicalKey{}, "b.bin",
		bytes.NewReader(content), int64(len(content)), 0); werr != nil {
		t.Fatalf("WriteFile: %v", werr)
	}
	// ② 读回明文一致（写路径语义正确）。
	for _, name := range []string{"a.bin", "b.bin"} {
		rc, rerr := sfs.OpenRead(context.Background(), name)
		if rerr != nil {
			t.Fatalf("读回 %s: %v", name, rerr)
		}
		got, _ := io.ReadAll(rc)
		_ = rc.Close()
		if !bytes.Equal(got, content) {
			t.Fatalf("%s 读回内容不符", name)
		}
	}
	// ③ 后端绝不能在 WriteFile 里看到 staged ctx（那正是 tee 被旁路的形态）。
	backend.mu.Lock()
	ctxUse := append([]string(nil), backend.ctxUse...)
	backend.mu.Unlock()
	if len(ctxUse) != 0 {
		t.Fatalf("内层 WriteFile 看到 staged ctx（写穿 tee 会被旁路）：%v", ctxUse)
	}
	// ④ 缓存条目必须被回填（clean），且内容等于落盘密文（不是明文）。
	entries := pool.Entries()
	if len(entries) == 0 {
		t.Fatal("缓存条目未被回填（能力接口未被使用 ⇒ Important-1 回归）")
	}
	plains := 0
	for _, e := range entries {
		if !strings.HasPrefix(e.Path, "alice/user/docs/") {
			t.Fatalf("条目路径未落在密文前缀下: %q", e.Path)
		}
		if e.State != cache.StateClean {
			t.Fatalf("回填条目状态 = %q, want clean", e.State)
		}
		v, err := os.ReadFile(filepath.Join(pool.Root(e.Storage), filepath.FromSlash(e.Ref().LocalName())))
		if err != nil {
			t.Fatalf("读缓存文件: %v", err)
		}
		if bytes.Contains(v, []byte("plaintext-payload-")) {
			plains++
		}
	}
	if plains != 0 {
		t.Fatalf("缓存落盘内容含明文（%d 条）", plains)
	}
}
