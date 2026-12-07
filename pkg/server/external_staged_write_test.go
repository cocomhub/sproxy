// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// external_staged_write_test.go 是 C1（任务 15 审查）的回归：外部卷转存的中间态收敛必须走
// `sync.StagedPathReuse`（`WriteFromStagedPath`）通道，**不得**把路径塞进 ctx。
//
// 为什么 ctx 通道会造成真实损害（已逐层核实）：ctx 会被内层写面原样继承——
//  1. 外部卷用户视图恒经 `trusted.Wrap`：其写 `.meta` sidecar 复用同一 ctx ⇒ 若 ctx 里有
//     staged 路径，内层会把**整份明文用户文件**当成 sidecar 内容（sidecar 反序列化失败、
//     远端多一份整文件副本、可信校验失效）；
//  2. secretdata 的 write 内核用同一 ctx 上传密文块 ⇒ 明文进入远端。
//
// 本文件的断言落在真实产物上（sidecar 是 JSON、主文件内容逐字节一致、ctx 未被污染）。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal/mockkdf"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/files/meta"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
	"github.com/cocomhub/sproxy/pkg/volume/secretdata"
	"github.com/cocomhub/sproxy/pkg/volume/trusted"
)

// stagedMemoFS 是内存外部卷后端（可观察写入的每个键），并实现 `StagedPathReuse`：
// 记录经该通道收到的已暂存路径与 ctx 里的 staged 值（后者必须恒空——C1 回归）。
type stagedMemoFS struct {
	files map[string][]byte

	stagedCalls    int
	stagedPaths    []string
	ctxStagedSeen  []string
	writeFileCalls int
}

func newStagedMemoFS() *stagedMemoFS { return &stagedMemoFS{files: map[string][]byte{}} }

func (m *stagedMemoFS) ListDir(context.Context, string) ([]syncpkg.Entry, error) { return nil, nil }

func (m *stagedMemoFS) Stat(_ context.Context, p string) (*syncpkg.Entry, error) {
	b, ok := m.files[p]
	if !ok {
		return nil, nil
	}
	return &syncpkg.Entry{Name: filepath.Base(p), Path: p, Size: int64(len(b))}, nil
}

func (m *stagedMemoFS) OpenRead(_ context.Context, p string) (io.ReadCloser, error) {
	b, ok := m.files[p]
	if !ok {
		return nil, os.ErrNotExist
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func (m *stagedMemoFS) WriteFile(ctx context.Context, _ syncpkg.LogicalKey, p string, r io.Reader, _ int64, _ int64) error {
	m.writeFileCalls++
	// 忠实模拟真实后端（baidupcs StorageFS）：ctx 带已暂存路径时**优先消费它**、忽略 reader。
	// 这正是 C1 的缺陷放大器——能把「ctx 被污染」直接变成可观测的错误产物。
	if staged, ok := syncpkg.StagedLocalPathFrom(ctx); ok {
		m.ctxStagedSeen = append(m.ctxStagedSeen, p+" <- "+staged)
		b, err := os.ReadFile(staged)
		if err != nil {
			return err
		}
		m.files[p] = b
		return nil
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	m.files[p] = b
	return nil
}

func (m *stagedMemoFS) Rename(_ context.Context, from, to string) error {
	m.files[to] = m.files[from]
	delete(m.files, from)
	return nil
}

func (m *stagedMemoFS) Delete(_ context.Context, p string) error {
	delete(m.files, p)
	return nil
}

func (m *stagedMemoFS) MakeDir(context.Context, string) error { return nil }

func (m *stagedMemoFS) WriteFromStagedPath(ctx context.Context, relPath, stagedPath string, _ int64, _ int64) error {
	m.stagedCalls++
	m.stagedPaths = append(m.stagedPaths, stagedPath)
	if staged, ok := syncpkg.StagedLocalPathFrom(ctx); ok {
		m.ctxStagedSeen = append(m.ctxStagedSeen, staged)
	}
	b, err := os.ReadFile(stagedPath)
	if err != nil {
		return err
	}
	m.files[relPath] = b
	return nil
}

var _ syncpkg.StagedPathReuse = (*stagedMemoFS)(nil)

// stagedSinkHarness 构造「外部卷写面 = SkipVerify 的 trusted.Wrap(stagedMemoFS)」的 Handlers。
//
// SkipVerify=true 只关**读侧校验**（sidecar 仍恒生成），使测试只需断言写入产物；若不关，
// trusted 的写后交叉校验会读回主文件比对末块（内存后端可读，其实也能过）。
func stagedSinkHarness(t *testing.T, backend syncpkg.FS) (*Handlers, *externalUploadSink) {
	t.Helper()
	h := newExternalTestEnv(t, volume.Volume{Name: "b.ext", Type: "baidupcs", DirectLink: true}, &extFS{files: map[string]string{}})
	cfg := h.cfgPtr.Load()
	next := *cfg
	next.TrustedVolume.SkipVerify = true
	h.cfgPtr.Store(&next)

	sink := &externalUploadSink{
		fs:    trusted.Wrap(backend, trusted.Options{Logger: testLogger()}),
		v:     volume.Volume{Name: "b.ext"},
		owner: "alice",
	}
	return h, sink
}

// writeStagedThrough 以文件为源，经 `externalUploadSink.WriteFromStagedPath` 写出 rel。
func writeStagedThrough(t *testing.T, sink *externalUploadSink, rel string, content []byte) {
	t.Helper()
	staged := filepath.Join(t.TempDir(), "staged.bin")
	if err := os.WriteFile(staged, content, 0o600); err != nil {
		t.Fatalf("预置暂存文件: %v", err)
	}
	if err := sink.WriteFromStagedPath(context.Background(), rel, staged, int64(len(content)), 0); err != nil {
		t.Fatalf("WriteFromStagedPath: %v", err)
	}
	// 只读契约：源文件必须原样保留。
	if after, err := os.ReadFile(staged); err != nil || !bytes.Equal(after, content) {
		t.Fatalf("暂存文件被改动（违反只读契约）: err=%v", err)
	}
}

// TestExternalSink_StagedWrite_TrustedSidecarIsJSON 是 C1 的主回归：
//   - 主文件内容逐字节一致；
//   - **`.meta` sidecar 是合法 JSON 且可反序列化**（此前会变成整份明文用户文件 ⇒ 反序列化
//     失败 + 远端多一份整文件副本）；
//   - **sidecar 写绝不携带 staged ctx**（主文件写可以携带——那是 trusted 给内层做零拷贝的
//     通道，内容与主文件相同；sidecar 携带则内层会把明文当成 sidecar 内容）。
func TestExternalSink_StagedWrite_TrustedSidecarIsJSON(t *testing.T) {
	t.Parallel()
	backend := newStagedMemoFS()
	_, sink := stagedSinkHarness(t, backend)

	content := bytes.Repeat([]byte("plain-user-bytes-"), 37) // 592B
	writeStagedThrough(t, sink, "user/docs/movie.bin", content)

	if got := backend.files["alice/user/docs/movie.bin"]; !bytes.Equal(got, content) {
		t.Fatalf("主文件内容不符: len=%d", len(got))
	}
	sidecar, ok := backend.files["alice/meta/docs/movie.bin.meta"]
	if !ok {
		t.Fatalf("sidecar 缺失（keys=%v）", keysOf(backend.files))
	}
	if bytes.Equal(sidecar, content) {
		t.Fatal("sidecar 变成了整份明文用户文件（C1 回归）")
	}
	var fm meta.FileMeta
	if err := json.Unmarshal(sidecar, &fm); err != nil {
		t.Fatalf("sidecar 不是合法 JSON（C1 回归）: %v", err)
	}
	if fm.Size != int64(len(content)) {
		t.Fatalf("sidecar Size=%d want %d", fm.Size, len(content))
	}
	if fm.TotalSHA256 != testutil.SHA256Hex(content) {
		t.Fatalf("sidecar TotalSHA256 必须描述本次内容（meta 未被 staged 写绕过）：%s", fm.TotalSHA256)
	}
	if _, err := meta.Unmarshal(sidecar); err != nil {
		t.Fatalf("sidecar 反序列化失败（C1 回归）: %v", err)
	}
	for _, entry := range backend.ctxStagedSeen {
		if strings.Contains(entry, "/meta/") {
			t.Fatalf("sidecar 写携带了 staged ctx（C1：内层会把明文当 sidecar 内容）：%s", entry)
		}
	}
	if backend.writeFileCalls == 0 {
		t.Fatal("trusted 应据 stagedPath 走写内核（主文件 + sidecar 两次写）")
	}
}

// TestExternalSink_StagedWrite_SecretdataStoresCiphertext 是 C1 的第二条回归（secretdata）：
// 即使调用方 ctx 里**已经**带着明文 staging 路径（旧缺陷的形态），secretdata 落盘的也必须是
// **密文**（不等于明文），且读回解密后与明文一致——写内核不能把继承来的 staged ctx 当内容。
func TestExternalSink_StagedWrite_SecretdataStoresCiphertext(t *testing.T) {
	t.Parallel()
	backend := newStagedMemoFS()
	sd, err := secretdata.NewFS(backend, secretdata.Options{
		Algorithm: mockkdf.MockAlgorithmName,
		Secret:    []byte("test-secret-key-for-staged-01"),
		TempDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("secretdata.NewFS: %v", err)
	}

	content := []byte("TOP-SECRET-PLAINTEXT-PAYLOAD")
	staged := filepath.Join(t.TempDir(), "staged.bin")
	if err := os.WriteFile(staged, content, 0o600); err != nil {
		t.Fatalf("预置暂存文件: %v", err)
	}
	// 故意携带 staged ctx（模拟 C1 缺陷的继承形态）：实现必须自行剥离。
	ctx := syncpkg.WithStagedLocalPath(context.Background(), staged)
	if werr := sd.WriteFromStagedPath(ctx, "user/docs/secret.bin", staged, int64(len(content)), 0); werr != nil {
		t.Fatalf("WriteFromStagedPath: %v", werr)
	}

	// 远端不得出现明文：任何已落盘对象都不得包含完整明文负载。
	for name, b := range backend.files {
		if bytes.Contains(b, content) {
			t.Fatalf("远端对象 %q 含明文（C1 回归）", name)
		}
	}
	// 读回解密后内容一致（证明写路径语义正确，而非写坏了）。
	rc, rerr := sd.OpenRead(context.Background(), "user/docs/secret.bin")
	if rerr != nil {
		t.Fatalf("读回失败: %v", rerr)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if !bytes.Equal(got, content) {
		t.Fatalf("读回内容不符: %q", got)
	}
}

// keysOf 返回内存后端的键集合（失败信息用）。
func keysOf(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// _ 保证 files 包在本文件被引用（UploadSink 语义断言归属）。
var _ files.UploadSink = (*externalUploadSink)(nil)

// stagedProxyFS 是**透明代理**（只转发 FS 七方法 + staging 复用能力，不实现 meta.Provider /
// Inner）：用于在测试里构造「trusted.Wrap 之上的实际链」，同时忠实保留「内层收到 ctx」的
// 语义（真实装饰器就是这样转发的）。
type stagedProxyFS struct{ inner syncpkg.FS }

func (p *stagedProxyFS) ListDir(ctx context.Context, dir string) ([]syncpkg.Entry, error) {
	return p.inner.ListDir(ctx, dir)
}

func (p *stagedProxyFS) Stat(ctx context.Context, d string) (*syncpkg.Entry, error) {
	return p.inner.Stat(ctx, d)
}

func (p *stagedProxyFS) OpenRead(ctx context.Context, d string) (io.ReadCloser, error) {
	return p.inner.OpenRead(ctx, d)
}

func (p *stagedProxyFS) WriteFile(ctx context.Context, key syncpkg.LogicalKey, d string, r io.Reader, size, mtime int64) error {
	return p.inner.WriteFile(ctx, key, d, r, size, mtime)
}

func (p *stagedProxyFS) Rename(ctx context.Context, from, to string) error {
	return p.inner.Rename(ctx, from, to)
}

func (p *stagedProxyFS) Delete(ctx context.Context, d string) error { return p.inner.Delete(ctx, d) }

func (p *stagedProxyFS) MakeDir(ctx context.Context, d string) error { return p.inner.MakeDir(ctx, d) }

func (p *stagedProxyFS) WriteFromStagedPath(ctx context.Context, relPath, stagedPath string, size, mtime int64) error {
	sp, ok := p.inner.(syncpkg.StagedPathReuse)
	if !ok {
		return fmt.Errorf("代理内层未实现 WriteFromStagedPath: %w", syncpkg.ErrUnsupported)
	}
	return sp.WriteFromStagedPath(ctx, relPath, stagedPath, size, mtime)
}

var _ syncpkg.StagedPathReuse = (*stagedProxyFS)(nil)

// newServerCachePool 为组合链测试构造单盘缓存池。
func newServerCachePool(t *testing.T) *cache.Pool {
	t.Helper()
	store, err := cache.OpenStore(filepath.Join(t.TempDir(), "cache-state.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	pool, err := cache.Open(cache.Config{
		Storages:      []cache.Storage{{Index: 0, Root: t.TempDir(), MaxBytes: 1 << 20}},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: 1 << 20,
	})
	if err != nil {
		t.Fatalf("Open pool: %v", err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	return pool
}

// TestTrustedCachedChain_StagedWriteBackfillsAndKeepsOldEntry 锁定第 3 轮 Important 的
// 第一种真实后果：trusted 必须经 `inner.WriteFromStagedPath`（能力接口）交付，而不是把
// staged 路径塞进 `inner.WriteFile` 的 ctx——否则 CachedFS 的 tee 拿不到字节（内层见 ctx
// 直接返回）⇒ 不回填且 invalidateObject 删掉旧 clean 条目。
func TestTrustedCachedChain_StagedWriteBackfillsAndKeepsOldEntry(t *testing.T) {
	t.Parallel()
	backend := newStagedMemoFS() // 忠实模型：「WriteFile 见 ctx staged 就优先消费它」
	pool := newServerCachePool(t)
	cfs, err := cache.NewCachedFS(backend, pool, cache.FSOptions{Volume: "v"})
	if err != nil {
		t.Fatalf("NewCachedFS: %v", err)
	}
	tv, ok := trusted.Wrap(cfs, trusted.Options{Logger: testLogger()}).(*trusted.TrustedVolumeFS)
	if !ok {
		t.Fatal("CachedFS 不实现 meta.Provider ⇒ trusted.Wrap 应返回 TrustedVolumeFS")
	}

	const key = "o/user/cached.bin"
	// 预置旧 clean 条目（模拟该路径已有缓存）。
	if werr := cfs.WriteFile(context.Background(), syncpkg.LogicalKey{Owner: "o"}, key, bytes.NewReader([]byte("old")), 3, 0); werr != nil {
		t.Fatalf("预置旧缓存: %v", werr)
	}

	content := []byte("new-staged-content")
	staged := filepath.Join(t.TempDir(), "staged.bin")
	if err := os.WriteFile(staged, content, 0o600); err != nil {
		t.Fatalf("预置暂存文件: %v", err)
	}
	if werr := tv.WriteFromStagedPath(context.Background(), key, staged, int64(len(content)), 0); werr != nil {
		t.Fatalf("WriteFromStagedPath: %v", werr)
	}

	// ① 缓存条目必须存在（回填）且内容是本次写入；旧条目不得被误删。
	e, ok := pool.Lookup(cache.EntryRef{Owner: "o", Volume: "v", Path: key})
	if !ok || e.State != cache.StateClean {
		t.Fatalf("staged 写穿必须回填 clean 条目（旧条目不得被误删）：%+v ok=%v", e, ok)
	}
	got, rerr := os.ReadFile(filepath.Join(pool.Root(0), "v", filepath.FromSlash(key)))
	if rerr != nil || !bytes.Equal(got, content) {
		t.Fatalf("缓存内容不符: %q err=%v", got, rerr)
	}
	// ② 主文件经能力接口交付（后端 stagedCalls>0），且任何 WriteFile 都未看到 staged ctx。
	if backend.stagedCalls == 0 {
		t.Fatal("trusted 必须经 inner.WriteFromStagedPath 交付（能力接口），而不是 WriteFile+ctx")
	}
	for _, entry := range backend.ctxStagedSeen {
		t.Fatalf("inner.WriteFile 绝不应看到 staged ctx（C1 同形态）：%s", entry)
	}
	// ③ sidecar 照常生成且是 JSON。
	sidecar, ok := backend.files[meta.MetaPath(key)]
	if !ok {
		t.Fatalf("sidecar 缺失（keys=%v）", keysOf(backend.files))
	}
	if _, merr := meta.Unmarshal(sidecar); merr != nil {
		t.Fatalf("sidecar 反序列化失败: %v", merr)
	}
}

// TestTrustedSecretdataChain_StagedWriteKeepsPlaintextOutOfRemote 锁定第 3 轮 Important 的
// 第二种真实后果：trusted 若把 staged 塞进 `inner.WriteFile` 的 ctx，secretdata 的内存/去重
// 路径会把**明文**透给内层；经能力接口交付后远端只应看到密文。
func TestTrustedSecretdataChain_StagedWriteKeepsPlaintextOutOfRemote(t *testing.T) {
	t.Parallel()
	backend := newStagedMemoFS() // 内层忠实模型：ctx 有 staged 就优先消费
	sd, err := secretdata.NewFS(backend, secretdata.Options{
		Algorithm: mockkdf.MockAlgorithmName,
		Secret:    []byte("test-secret-key-for-trusted-chain"),
		TempDir:   t.TempDir(),
		Dedup:     true, // 强制内存/去重路径（该路径在 tainted ctx 下会透传明文）
	})
	if err != nil {
		t.Fatalf("secretdata.NewFS: %v", err)
	}
	// 透明代理让 trusted.Wrap 真正包一层（secretdata 自身是 meta.Provider，Wrap 会短路）。
	tv, ok := trusted.Wrap(&stagedProxyFS{inner: sd}, trusted.Options{Logger: testLogger()}).(*trusted.TrustedVolumeFS)
	if !ok {
		t.Fatal("代理不实现 meta.Provider ⇒ trusted.Wrap 应返回 TrustedVolumeFS")
	}

	content := []byte("TRUSTED-CHAIN-PLAINTEXT-PAYLOAD")
	staged := filepath.Join(t.TempDir(), "staged.bin")
	if err := os.WriteFile(staged, content, 0o600); err != nil {
		t.Fatalf("预置暂存文件: %v", err)
	}
	if werr := tv.WriteFromStagedPath(context.Background(), "user/docs/s.bin", staged, int64(len(content)), 0); werr != nil {
		t.Fatalf("WriteFromStagedPath: %v", werr)
	}

	for name, b := range backend.files {
		if bytes.Contains(b, content) {
			t.Fatalf("远端对象 %q 含明文（trusted 把 staged 塞回 inner.WriteFile 的 ctx）：", name)
		}
	}
	rc, rerr := sd.OpenRead(context.Background(), "user/docs/s.bin")
	if rerr != nil {
		t.Fatalf("读回失败: %v", rerr)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if !bytes.Equal(got, content) {
		t.Fatalf("读回内容不符: %q", got)
	}
}
