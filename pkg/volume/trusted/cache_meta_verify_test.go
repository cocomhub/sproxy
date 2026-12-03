// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package trusted_test

// cache_meta_verify_test.go 钉住「可信卷写后交叉校验」在缓存装饰器之下的口径。
//
// 生产装饰链是 `trusted.Wrap(CapacityFS(CachedFS(raw)))`（`pkg/server/routes.go` 的
// VolumeView 装饰器 + `capacity.SetFSDecorator`）。`TrustedVolumeFS.verifyWriteMeta` 用
// `inner.Stat` 复核「主文件是否仍是刚落的 meta 描述的内容」；而当 `CachedFS` 上存在
// **同路径的 awaiting_upload 条目**时，`CachedFS.Stat` 会**合成**该条目的本地大小（设计 §8.3
// 「Stat 合成」——那是给存在性门用的既有语义）。二者叠加会形成一个数据面缺陷：
//
//	本次写入因容量预检失败走 fail-open 直传（未进写穿）→ 远端写成功、CachedFS 只失效
//	clean、**保留** awaiting_upload（它是待补传的唯一副本）→ trusted 落 sidecar → 写后复核读到
//	**合成的旧大小** ⇒ 判「主文件与 meta 不一致」⇒ 删掉**刚写好的正确 sidecar**。
//
// 后果：该对象此后读路径降级为「无 sidecar ⇒ 不校验」（可信卷的完整性承诺静默消失），
// 直到下一次成功写穿才自愈。

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
	"github.com/cocomhub/sproxy/pkg/volume/trusted"
)

// newCachedChain 构造 `trusted.Wrap(CachedFS(LocalFS))` 与它背后的单盘缓存池。
//
// maxEntryBytes 直接决定「写多大的文件会被 CachedFS 判为不可缓存」——用例用它制造
// `beginTeeWrite` 的容量预检失败分支（fail-open 直传），这是生产里 pool.Reserve /
// pool.BeginWrite 失败的等价形态。
func newCachedChain(t *testing.T, maxEntryBytes int64) (syncpkg.FS, *cache.Pool, *syncpkg.LocalFS) {
	t.Helper()
	dir := t.TempDir()
	inner := syncpkg.NewLocalFS(filepath.Join(dir, "remote"), nil)
	store, err := cache.OpenStore(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	pool, err := cache.Open(cache.Config{
		Storages:      []cache.Storage{{Index: 0, Root: filepath.Join(dir, "disk"), MaxBytes: 1 << 20}},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: maxEntryBytes,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if cerr := pool.Close(); cerr != nil {
			t.Errorf("Close: %v", cerr)
		}
	})
	cfs, err := cache.NewCachedFS(inner, pool, cache.FSOptions{Volume: "v"})
	if err != nil {
		t.Fatalf("NewCachedFS: %v", err)
	}
	return trusted.Wrap(cfs, trusted.Options{}), pool, inner
}

// seedLocalOnly 在池里落一条同路径的 awaiting_upload 条目（模拟「上一轮写穿失败、待补传」）。
func seedLocalOnly(t *testing.T, pool *cache.Pool, p, body string) {
	t.Helper()
	ref := cache.EntryRef{Owner: strings.SplitN(p, "/", 2)[0], Volume: "v", Path: p}
	h, err := pool.BeginWrite(ref, int64(len(body)))
	if err != nil {
		t.Fatalf("BeginWrite: %v", err)
	}
	if _, werr := h.Write([]byte(body)); werr != nil {
		t.Fatalf("Write: %v", werr)
	}
	if cerr := h.Commit(int64(len(body)), cache.StateAwaitingUpload); cerr != nil {
		t.Fatalf("Commit: %v", cerr)
	}
}

// TestTrustedWriteFile_FailOpenPassthroughKeepsSidecar 锁定：本次写因容量预检失败走
// fail-open 直传（远端已成功），同路径遗留的 awaiting_upload 使 `CachedFS.Stat` 合成本地大小，
// 写后复核**不得**因此判定「主文件与 meta 不一致」而删掉刚落的 sidecar。
func TestTrustedWriteFile_FailOpenPassthroughKeepsSidecar(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.bin"
	// 单条目上限 8B：写入 16B ⇒ CachedFS 容量预检失败 ⇒ 直传（不消费输入、不建中间文件）。
	chain, pool, _ := newCachedChain(t, 8)
	seedLocalOnly(t, pool, p, "old") // 3B，与新内容 16B 不同

	body := strings.Repeat("n", 16)
	if err := chain.WriteFile(t.Context(), syncpkg.LogicalKey{}, p, strings.NewReader(body), int64(len(body)), 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	pv, ok := chain.(meta.Provider)
	if !ok {
		t.Fatal("链上应实现 meta.Provider")
	}
	fm, ferr := pv.FileMeta(t.Context(), p)
	if ferr != nil {
		t.Fatalf("写成功后 sidecar 必须存在（本次写已成功交付内容）：%v", ferr)
	}
	if fm.Size != int64(len(body)) {
		t.Fatalf("sidecar.Size = %d，want %d", fm.Size, len(body))
	}
	if fm.TotalSHA256 == "" {
		t.Fatal("sidecar 缺少整文件哈希")
	}
	// 对照：内容确实写到了远端。
	rc, rerr := chain.OpenRead(t.Context(), p)
	if rerr != nil {
		t.Fatalf("OpenRead: %v", rerr)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if context.Cause(t.Context()) != nil {
		t.Fatal("unexpected ctx error")
	}
	if string(got) != body {
		t.Fatalf("读回内容 = %q", got)
	}
}

// TestTrustedWriteFile_MainWriteFailsLeavesNoSidecar 锁定「数据文件完整上传之后再写 meta」的
// 写序：主文件写入失败时**不得**留下 sidecar（否则 sidecar 会描述一份远端并不存在的内容，
// 读路径会按它校验并硬失败——比「无 sidecar ⇒ 不校验」严重）。
//
// 这条与上一用例互补：上一用例锁「主文件写成功后 sidecar 必须保留」，本用例锁反方向。
func TestTrustedWriteFile_MainWriteFailsLeavesNoSidecar(t *testing.T) {
	t.Parallel()
	chain, _, inner := newCachedChain(t, 1<<20)
	failing := &failMainWriteFS{FS: chain}
	tv := trusted.Wrap(failing, trusted.Options{})
	const p = "alice/user/docs/b.bin"
	body := "payload-that-never-lands"
	if err := tv.WriteFile(t.Context(), syncpkg.LogicalKey{}, p, strings.NewReader(body), int64(len(body)), 0); err == nil {
		t.Fatal("主文件写失败必须返回错误")
	}
	// 注意：`sync.LocalFS.Stat` 对不存在的路径返回 (nil, nil)，故必须同时判 e。
	if e, serr := inner.Stat(t.Context(), meta.MetaPath(p)); serr == nil && e != nil {
		t.Fatal("主文件写失败时不得落 sidecar（否则它描述远端不存在的内容，读侧恒失配）")
	}
}

// failMainWriteFS 让**主文件**写入恒失败（sidecar 写仍透传，用于验证器检验写序）。
type failMainWriteFS struct{ syncpkg.FS }

func (f *failMainWriteFS) WriteFile(ctx context.Context, key syncpkg.LogicalKey, p string, r io.Reader, size, mtime int64) error {
	if meta.IsMetaPath(p) {
		return f.FS.WriteFile(ctx, key, p, r, size, mtime)
	}
	return errors.New("injected main-write failure")
}

// TestTrustedWriteMetaUsesSourceStatNotSynthesized 锁定 `sync.SourceStatter` 通道：写后交叉
// 校验必须用**底层事实**的 size，而不是被缓存装饰器合成的本地预览大小。
//
// 这是 H1 的根因级加固（cache 侧失效只是消除一个来源）：只要链上有任何一层会改写 `Stat`，
// 校验就可能读到「合成值 ⇒ 误删正确 sidecar」。本例用一个「Stat 恒返回旧大小、SourceStat
// 返回真实大小」的内层直接模拟该形态，不依赖缓存实现细节。
func TestTrustedWriteMetaUsesSourceStatNotSynthesized(t *testing.T) {
	t.Parallel()
	inner := &synthStatFS{LocalFS: syncpkg.NewLocalFS(t.TempDir(), nil), synthSize: 3}
	tv := trusted.Wrap(inner, trusted.Options{})
	const p = "user/a.bin"
	body := "payload-of-sixteen"[:16]
	if err := tv.WriteFile(t.Context(), syncpkg.LogicalKey{}, p, strings.NewReader(body), int64(len(body)), 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	pv, ok := tv.(meta.Provider)
	if !ok {
		t.Fatal("可信卷应实现 meta.Provider")
	}
	fm, ferr := pv.FileMeta(t.Context(), p)
	if ferr != nil {
		t.Fatalf("写成功后 sidecar 必须保留（不得因合成 size 被误删）：%v", ferr)
	}
	if fm.Size != int64(len(body)) {
		t.Fatalf("sidecar.Size = %d，want %d", fm.Size, len(body))
	}
	// 对照：普通 Stat 仍是合成值 —— 证明本用例确实覆盖了合成形态（否则用例是假绿）。
	if e, _ := inner.Stat(t.Context(), p); e == nil || e.Size != 3 {
		t.Fatalf("前置条件失效：普通 Stat 应返回合成值 3，got %+v", e)
	}
}

// synthStatFS 模拟「Stat 被本层改写、SourceStat 返回底层事实」的装饰器形态。
type synthStatFS struct {
	*syncpkg.LocalFS
	synthSize int64
}

func (f *synthStatFS) Stat(ctx context.Context, p string) (*syncpkg.Entry, error) {
	e, err := f.LocalFS.Stat(ctx, p)
	if err != nil || e == nil {
		return e, err
	}
	clone := *e
	clone.Size = f.synthSize
	return &clone, nil
}

func (f *synthStatFS) SourceStat(ctx context.Context, p string) (*syncpkg.Entry, error) {
	return f.LocalFS.Stat(ctx, p)
}

var _ syncpkg.SourceStatter = (*synthStatFS)(nil)
