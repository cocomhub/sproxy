// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumecache

// volume_cache_recover_test.go 钉住任务 14 的装配接线：
//   - 无池/无卷视图/nil wiring ⇒ 不注册恢复入口（不空转）；
//   - `awaiting_upload` 条目经**卷视图**反向上传（这里以 stub 视图代表完整用户视图）；
//   - 补传幂等 Stat 必须**绕过** `CachedFS.Stat` 的 awaiting_upload 元信息合成
//     （否则判定恒「远端一致」⇒ 永不真正上传）。

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/config"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// recoverViewsStub 是 CacheVerifyViews 的替身（固定返回同一卷视图，忽略卷名）。
type recoverViewsStub struct{ fs syncpkg.FS }

func (s recoverViewsStub) VolumeView(string, registry.ViewUse) (syncpkg.FS, bool) {
	if s.fs == nil {
		return nil, false
	}
	return s.fs, true
}

var _ CacheVerifyViews = recoverViewsStub{}

// lockedRecoverFS 是并发安全的极简远端 FS（补传在后台 goroutine 写、测试在主 goroutine 读，
// extFS 无锁 ⇒ 会触发 race）。
type lockedRecoverFS struct {
	mu    sync.Mutex
	files map[string]string
}

func newLockedRecoverFS() *lockedRecoverFS {
	return &lockedRecoverFS{files: map[string]string{}}
}

func (f *lockedRecoverFS) ListDir(context.Context, string) ([]syncpkg.Entry, error) { return nil, nil }

func (f *lockedRecoverFS) Stat(_ context.Context, p string) (*syncpkg.Entry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	data, ok := f.files[p]
	if !ok {
		return nil, nil
	}
	return &syncpkg.Entry{Name: filepath.Base(p), Path: p, Size: int64(len(data))}, nil
}

func (f *lockedRecoverFS) OpenRead(_ context.Context, p string) (io.ReadCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	data, ok := f.files[p]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return io.NopCloser(strings.NewReader(data)), nil
}

func (f *lockedRecoverFS) WriteFile(_ context.Context, _ syncpkg.LogicalKey, p string, r io.Reader, _, _ int64) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	f.mu.Lock()
	f.files[p] = string(data)
	f.mu.Unlock()
	return nil
}

func (f *lockedRecoverFS) Rename(context.Context, string, string) error { return nil }
func (f *lockedRecoverFS) Delete(context.Context, string) error         { return nil }
func (f *lockedRecoverFS) MakeDir(context.Context, string) error        { return nil }

func (f *lockedRecoverFS) get(p string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.files[p]
}

var _ syncpkg.FS = (*lockedRecoverFS)(nil)

// TestCacheRecoverLegacies_NilSafe 无池/无视图 ⇒ nil（装配层不注册空恢复入口）。
func TestCacheRecoverLegacies_NilSafe(t *testing.T) {
	t.Parallel()
	var nilWiring *Service
	if got := nilWiring.CacheRecoverLegacies(recoverViewsStub{fs: &extFS{files: map[string]string{}}}); got != nil {
		t.Fatalf("nil wiring 应返回 nil，got %d 项", len(got))
	}
	w := newCacheWiringFixture(t, nil)
	if got := w.CacheRecoverLegacies(nil); got != nil {
		t.Fatalf("无卷视图应返回 nil，got %d 项", len(got))
	}
}

// TestCacheRecoverLegacy_UploadsAwaitingUploadThroughView 待补传条目经视图写回远端并转 clean。
func TestCacheRecoverLegacy_UploadsAwaitingUploadThroughView(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, nil)
	pool := w.PoolByName(cacheWiringTestPool)
	if pool == nil {
		t.Fatal("缓存池未打开")
	}
	const path = "alice/user/a.bin"
	ref := cache.EntryRef{Owner: "alice", Volume: "ext", Path: path}
	storeCacheAwaitingUpload(t, pool, ref, []byte("payload"))

	raw := &extFS{files: map[string]string{}}
	legacies := w.CacheRecoverLegacies(recoverViewsStub{fs: raw})
	if len(legacies) != 1 || legacies[0].Kind != "cache" {
		t.Fatalf("应注册唯一的 cache 恢复入口，got %+v", legacies)
	}
	n, err := legacies[0].Recover(t.Context())
	if err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if raw.files[path] != "payload" {
		t.Fatalf("远端内容 = %q，want payload", raw.files[path])
	}
	if e, ok := pool.Lookup(ref); !ok || e.State != cache.StateClean {
		t.Fatalf("补传成功后应转 clean，got state=%q ok=%v", e.State, ok)
	}
}

// TestCacheRecoverStat_BypassesAwaitingUploadSynthesis 补传幂等 Stat 必须看远端真实事实。
//
// `CachedFS.Stat` 对 awaiting_upload 返回本地大小（本节点可见性合成）；若补传 Stat 走它，
// 「远端已一致」判定恒真 ⇒ 永不真正上传（数据只留在本地）。这里同时断言两个事实：
// 装饰器确实会合成，而 cacheRecoverStat 下探到原始远端后判定为不存在。
func TestCacheRecoverStat_BypassesAwaitingUploadSynthesis(t *testing.T) {
	t.Parallel()
	w, cfs := newCacheOpsFixture(t, nil)
	pool := w.PoolByName(cacheWiringTestPool)
	if pool == nil {
		t.Fatal("缓存池未打开")
	}
	const path = "alice/user/only-local.bin"
	ref := cache.EntryRef{Owner: "alice", Volume: "ext", Path: path}
	storeCacheAwaitingUpload(t, pool, ref, []byte("locals"))

	if e, err := cfs.Stat(t.Context(), path); err != nil || e == nil || e.Size != int64(len("locals")) {
		t.Fatalf("前置：CachedFS.Stat 应合成 awaiting_upload 元信息，e=%+v err=%v", e, err)
	}
	stat := cacheRecoverStat(cfs)
	if _, _, err := stat(t.Context(), "ext", path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("补传 Stat 必须绕过缓存合成并判定远端不存在，got %v", err)
	}
}

// TestCloseAtSizeReader_ClosesAtDeclaredSize 锁定句柄提前关闭：读满声明字节即关闭
// （Windows 上装饰链转正需要目标无打开句柄，见 volume_cache_recover.go 文件头）。
func TestCloseAtSizeReader_ClosesAtDeclaredSize(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "src.bin")
	if err := os.WriteFile(path, []byte("abcdef"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	r := &closeAtSizeReader{f: f, remaining: 4}
	buf := make([]byte, 8)
	n, rerr := io.ReadFull(r, buf[:4])
	if n != 4 || rerr != nil {
		t.Fatalf("读前 4 字节 n=%d err=%v", n, rerr)
	}
	if !r.closed {
		t.Fatal("读满声明大小后应立即关闭句柄")
	}
	// 关闭后继续读返回 EOF（不把剩余 2 字节交给 inner——声明大小是远端对象应有的长度）。
	if _, eof := r.Read(buf); !errors.Is(eof, io.EOF) {
		t.Fatalf("关闭后应返回 EOF，got %v", eof)
	}
	if cerr := r.Close(); cerr != nil {
		t.Fatalf("重复 Close 应幂等，got %v", cerr)
	}
}

// TestCloseAtSizeReader_EOFCloses 源提前 EOF 也关闭句柄（不泄漏）。
func TestCloseAtSizeReader_EOFCloses(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "short.bin")
	if err := os.WriteFile(path, []byte("ab"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	r := &closeAtSizeReader{f: f, remaining: 10}
	buf := make([]byte, 8)
	// os.File 的短读即 EOF 信号（返回 n=2 且 err=nil）；句柄必须随之关闭。
	n, rerr := r.Read(buf)
	if n != 2 || rerr != nil {
		t.Fatalf("短读应返回 n=2 err=nil，got n=%d err=%v", n, rerr)
	}
	if !r.closed {
		t.Fatal("短读（EOF 前兆）后应立即关闭句柄")
	}
	if _, eof := r.Read(buf); !errors.Is(eof, io.EOF) {
		t.Fatalf("关闭后应返回 EOF，got %v", eof)
	}
}

// TestCloseAtSizeReader_EmptyFileEOFsWithoutSpin 空文件（声明大小 0）必须返回 EOF 而不是
// (0,nil)——后者会让 io.Copy 空转（永远无进展）。
func TestCloseAtSizeReader_EmptyFileEOFsWithoutSpin(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "empty.bin")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	r := &closeAtSizeReader{f: f, remaining: 0}
	if n, rerr := r.Read(make([]byte, 4)); n != 0 || !errors.Is(rerr, io.EOF) {
		t.Fatalf("声明大小 0 应立即 EOF，got n=%d err=%v", n, rerr)
	}
	if !r.closed {
		t.Fatal("空文件读后应关闭句柄")
	}
}

// TestTryRecoverVolume_LateDecoratedVolume 锁定 Important-1：启动恢复时视图不可用的晚装配卷，
// 在**装饰完成**后被按卷触发补传（这里用 stub 视图直接调用触发入口，断言上传与转 clean）。
func TestTryRecoverVolume_LateDecoratedVolume(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *config.Config) {
		cfg.Volumes = append(cfg.Volumes, config.VolumeConfig{
			Name: "ext", Type: "webdav", DirectLink: true, Extra: cacheWiringExtra(true),
		})
	})
	// bindVolumeSet 之前视图不可用 ⇒ 触发是安全 no-op（启动恢复阶段即此形态）。
	w.tryRecoverVolume("ext")
	pool := w.PoolByName(cacheWiringTestPool)
	if pool == nil {
		t.Fatal("缓存池未打开")
	}
	const path = "alice/user/late.bin"
	ref := cache.EntryRef{Owner: "alice", Volume: "ext", Path: path}
	storeCacheAwaitingUpload(t, pool, ref, []byte("payload"))

	raw := newLockedRecoverFS()
	w.mu.Lock()
	w.verifyViews = recoverViewsStub{fs: raw}
	w.mu.Unlock()
	// 关键：经**装饰入口**触发（buildCachedFS 末尾调用 tryRecoverVolume），不直接调触发函数
	// ——否则测试无法证明「晚装配卷被装饰后自动补传」这条接线。
	if got := w.Decorate("ext", raw); got == nil {
		t.Fatal("ext 应被缓存装饰")
	}

	testutil.WaitFor(t, 10*time.Second, func() bool { return raw.get(path) == "payload" },
		"晚装配卷被装饰后应触发补传（远端应收到内容）")
	if e, ok := pool.Lookup(ref); !ok || e.State != cache.StateClean {
		t.Fatalf("补传成功后应转 clean，got state=%q ok=%v", e.State, ok)
	}
}

// TestTryRecoverVolume_SingleFlight 同一卷并发触发只跑一轮（单飞；不重复远端写）。
func TestTryRecoverVolume_SingleFlight(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *config.Config) {
		cfg.Volumes = append(cfg.Volumes, config.VolumeConfig{
			Name: "ext", Type: "webdav", DirectLink: true, Extra: cacheWiringExtra(true),
		})
	})
	w.mu.Lock()
	w.verifyViews = recoverViewsStub{fs: newLockedRecoverFS()}
	w.mu.Unlock()
	if !w.beginRecover("ext") {
		t.Fatal("首次应取得单飞名额")
	}
	if w.beginRecover("ext") {
		t.Fatal("同一卷重复触发必须被单飞拦住")
	}
	w.endRecover("ext")
	if !w.beginRecover("ext") {
		t.Fatal("释放后应可再次取得名额")
	}
	w.endRecover("ext")
}

// TestCacheRecoverStatFor_UnavailableViewIsError 视图不可用时 Stat 返回错误（条目保留，不上传）。
func TestCacheRecoverStatFor_UnavailableViewIsError(t *testing.T) {
	t.Parallel()
	stat := cacheRecoverStatFor(recoverViewsStub{})
	if _, _, err := stat(t.Context(), "ext", "alice/user/a"); err == nil {
		t.Fatal("视图不可用应返回错误（条目保留）")
	}
}

// TestCacheRemoteHashFor_NoProviderIsEmpty 底层无 ChecksumProvider ⇒ 空串（补传不 promote）。
func TestCacheRemoteHashFor_NoProviderIsEmpty(t *testing.T) {
	t.Parallel()
	hash := cacheRemoteHashFor(recoverViewsStub{fs: &extFS{files: map[string]string{}}})
	got, err := hash(t.Context(), "ext", "alice/user/a")
	if err != nil || got != "" {
		t.Fatalf("无 checksum 能力应返回空串（无法判定），got %q err=%v", got, err)
	}
}

// TestBucketRelOf 锁定 LogicalKey.Rel 口径（去掉 owner 首段）。
func TestBucketRelOf(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"alice/user/a.bin": "user/a.bin",
		"alice":            "alice",
		"":                 "",
	}
	for in, want := range cases {
		if got := bucketRelOf(in); got != want {
			t.Errorf("bucketRelOf(%q) = %q，want %q", in, got, want)
		}
	}
}

// TestIsRecoverShutdownErr 锁定 P3：关闭/取消类补传错误只降 Debug，不当作远端故障。
func TestIsRecoverShutdownErr(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"canceled", context.Canceled, true},
		{"deadline", context.DeadlineExceeded, true},
		{"os_closed", os.ErrClosed, true},
		{"wrapped_canceled", fmt.Errorf("补传: %w", context.Canceled), true},
		{"remote", errors.New("远端 502"), false},
	}
	for _, tc := range cases {
		if got := isRecoverShutdownErr(tc.err); got != tc.want {
			t.Fatalf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}
