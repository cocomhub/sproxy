// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumecache

// invalidate_and_wiring_helpers_test.go 补齐 volumecache 剩余接线分支：
//   - invalidate（34.8%）：nil Service、精确对象失效（不误删同前缀子路径）、前缀失效、
//     装饰器分支（liveCFS）与失效失败只 Warn；
//   - persistPrivateFor（30%）：配置卷 extra.cache.persist_private / 用户卷 store / owner 空；
//   - cacheRemoteHashFor（46.2%）：视图不可用 / checksum provider 命中 / ErrNotExist 归一空 /
//     其它错误传播 / 后端不支持返回空；
//   - probeAvailable（33.3%）：注入 probeFn 与真实 DiskStats 回落；
//   - 导出访问器/测试钩子：VolumeCacheInfoExtra、VolumeCacheExtra、SetDeps、
//     MarkCipherSourceForTest/CipherPrefixesForTest/CipherPrefixesProviderForTest、VerifyBindingForTest。

import (
	"context"
	"errors"
	"io/fs"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/uservolume"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

func seedEntryForInvalidateTest(t *testing.T, pool *cache.Pool, ref cache.EntryRef, data []byte) {
	t.Helper()
	h, err := pool.BeginWrite(ref, int64(len(data)))
	if err != nil {
		t.Fatalf("BeginWrite: %v", err)
	}
	if _, werr := h.Write(data); werr != nil {
		t.Fatalf("Write: %v", werr)
	}
	if cerr := h.Commit(int64(len(data)), cache.StateClean); cerr != nil {
		t.Fatalf("Commit: %v", cerr)
	}
}

func TestInvalidatePathAndObject_Semantics(t *testing.T) {
	t.Parallel()
	// nil Service 安全。
	var nilSvc *Service
	nilSvc.InvalidatePath("ext", "a")
	nilSvc.InvalidateObject("ext", "a")

	w, cfs := newCacheOpsFixture(t, nil)
	pool := w.PoolByName(cacheWiringTestPool)
	if pool == nil {
		t.Fatal("池未打开")
	}
	// 未登记 liveCFS ⇒ 走池回落分支。
	refA := cache.EntryRef{Owner: "alice", Volume: "ext", Path: "alice/user/a"}
	refAB := cache.EntryRef{Owner: "alice", Volume: "ext", Path: "alice/user/ab"}
	refOther := cache.EntryRef{Owner: "alice", Volume: "ext", Path: "alice/user/other"}
	refDirX := cache.EntryRef{Owner: "alice", Volume: "ext", Path: "alice/user/dir/x"}
	refDirY := cache.EntryRef{Owner: "alice", Volume: "ext", Path: "alice/user/dir/y"}
	refDir2Z := cache.EntryRef{Owner: "alice", Volume: "ext", Path: "alice/user/dir2/z"}
	seedEntryForInvalidateTest(t, pool, refA, []byte("a"))
	seedEntryForInvalidateTest(t, pool, refAB, []byte("ab"))
	seedEntryForInvalidateTest(t, pool, refOther, []byte("o"))
	seedEntryForInvalidateTest(t, pool, refDirX, []byte("x"))
	seedEntryForInvalidateTest(t, pool, refDirY, []byte("y"))
	seedEntryForInvalidateTest(t, pool, refDir2Z, []byte("z"))

	w.InvalidateObject("ext", refA.Path)
	if _, ok := pool.Lookup(refA); ok {
		t.Fatal("精确对象失效应删除 a")
	}
	if _, ok := pool.Lookup(refAB); !ok {
		t.Fatal("精确对象失效不得连带删除 ab")
	}
	if _, ok := pool.Lookup(refOther); !ok {
		t.Fatal("精确对象失效不得删除无关对象")
	}
	// 精确对象失效不能退化成前缀语义：删除 dir/x 不得连带 dir/y。
	w.InvalidateObject("ext", refDirX.Path)
	if _, ok := pool.Lookup(refDirX); ok {
		t.Fatal("精确对象失效应删除 dir/x")
	}
	if _, ok := pool.Lookup(refDirY); !ok {
		t.Fatal("精确对象失效不得删除同目录其它对象 dir/y")
	}
	w.InvalidatePath("ext", "alice/user/dir")
	if _, ok := pool.Lookup(refDirY); ok {
		t.Fatal("前缀失效应删除 dir/y")
	}
	if _, ok := pool.Lookup(refDir2Z); !ok {
		t.Fatal("前缀失效不得删除同前缀名不同段的 dir2/z（路径段边界）")
	}
	if _, ok := pool.Lookup(refOther); !ok {
		t.Fatal("前缀失效不得删除无关对象")
	}

	// 装饰器分支（liveCFS 登记）：精确对象失效命中 cfs.InvalidateObject。
	w2, cfs2 := newCacheOpsFixture(t, nil)
	w2.mu.Lock()
	w2.liveCFS["ext"] = cfs2
	w2.mu.Unlock()
	pool2 := w2.PoolByName(cacheWiringTestPool)
	if pool2 == nil {
		t.Fatal("池未打开")
	}
	seedEntryForInvalidateTest(t, pool2, refDirX, []byte("x"))
	seedEntryForInvalidateTest(t, pool2, refDirY, []byte("y"))
	w2.InvalidateObject("ext", refDirX.Path)
	if _, ok := pool2.Lookup(refDirX); ok {
		t.Fatal("cfs 分支精确失效应删除 dir/x")
	}
	if _, ok := pool2.Lookup(refDirY); !ok {
		t.Fatal("cfs 分支精确失效不得删除 dir/y（不得退化成前缀）")
	}
	// 失效失败只 Warn（关闭池 ⇒ ErrPoolClosed），不 panic。
	_ = pool2.Close()
	w2.InvalidateObject("ext", refDirY.Path)
	w2.InvalidatePath("ext", refDirY.Path)
	_ = cfs
	_ = pool
}

func TestPersistPrivateFor_ConfigAndUserVolumes(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *config.Config) {
		cfg.Volumes = append(cfg.Volumes, config.VolumeConfig{
			Name: "ext", Type: "webdav", DirectLink: true, Extra: cacheWiringExtra(true),
		})
	})
	if !w.persistPrivateFor("ext", "alice") {
		t.Fatal("配置卷 extra.cache.persist_private=true 应返回 true")
	}
	if !w.persistPrivateFor("ext", "") {
		t.Fatal("配置卷判定不依赖 owner（owner 空也应 true）")
	}
	if w.persistPrivateFor("main", "alice") {
		t.Fatal("未声明 persist_private 的配置卷应 false")
	}
	if w.persistPrivateFor("ghost", "alice") {
		t.Fatal("未知卷应 false")
	}

	store := uservolume.New(t.TempDir())
	if err := store.Create("alice", uservolume.Volume{
		Name: "upriv", Owner: "alice", Type: "webdav", Extra: cacheWiringExtra(true),
	}); err != nil {
		t.Fatalf("Create upriv: %v", err)
	}
	pubExtra := map[string]any{"cache": map[string]any{"enabled": true, "pool": cacheWiringTestPool}}
	if err := store.Create("alice", uservolume.Volume{
		Name: "upub", Owner: "alice", Type: "webdav", Extra: pubExtra,
	}); err != nil {
		t.Fatalf("Create upub: %v", err)
	}
	w.BindUserVolumeStore(store)
	if !w.persistPrivateFor("upriv", "alice") {
		t.Fatal("用户卷 persist_private=true 应 true")
	}
	if w.persistPrivateFor("upub", "alice") {
		t.Fatal("用户卷未设 persist_private 应 false")
	}
	if w.persistPrivateFor("upriv", "") {
		t.Fatal("用户卷 owner 为空应 false（不能跨 owner 猜）")
	}
	if w.persistPrivateFor("ghost", "alice") {
		t.Fatal("未知用户卷应 false")
	}
}

type checksumFS struct {
	syncpkg.FS
	sum  string
	size int64
	err  error
}

func (c checksumFS) ChecksumAndSize(context.Context, string) (string, int64, error) {
	return c.sum, c.size, c.err
}

func TestCacheRemoteHashFor_Branches(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, nil)
	ctx := context.Background()

	// 视图不可用 ⇒ 报错。
	cb := w.cacheRemoteHashFor(nil)
	if _, err := cb(ctx, "ext", "alice/user/a"); err == nil {
		t.Fatal("视图不可用时 callback 应报错")
	}

	// provider 命中。
	views := &stubVerifyViews{entry: checksumFS{sum: "abc123", size: 9}}
	cb = w.cacheRemoteHashFor(views)
	sum, err := cb(ctx, "ext", "alice/user/a")
	if err != nil || sum != "abc123" {
		t.Fatalf("provider 命中应返回 checksum: %q %v", sum, err)
	}
	// ErrNotExist 归一为空串（无法判定，不 promote）。
	views.entry = checksumFS{err: fs.ErrNotExist}
	if sum, err := cb(ctx, "ext", "alice/user/a"); err != nil || sum != "" {
		t.Fatalf("ErrNotExist 应归一空串: %q %v", sum, err)
	}
	// 其它错误传播。
	boom := errors.New("远端读取失败")
	views.entry = checksumFS{err: boom}
	if _, err := cb(ctx, "ext", "alice/user/a"); !errors.Is(err, boom) {
		t.Fatalf("其它错误应传播，got %v", err)
	}
	// 后端不支持 ChecksumProvider ⇒ 空串 + nil。
	views.entry = &extFS{files: map[string]string{}}
	if sum, err := cb(ctx, "ext", "alice/user/a"); err != nil || sum != "" {
		t.Fatalf("不支持 provider 应空串 nil: %q %v", sum, err)
	}
}

func TestProbeAvailable_InjectedAndFallback(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, nil)
	ctx := context.Background()
	w.probeFn = func(context.Context, string) (int64, error) { return 12345, nil }
	if free, err := w.probeAvailable(ctx, "/ignored"); err != nil || free != 12345 {
		t.Fatalf("注入 probeFn 应直接返回: %d %v", free, err)
	}
	// probeFn=nil ⇒ 回落真实 DiskStats（临时目录）。
	w.probeFn = nil
	free, err := w.probeAvailable(ctx, t.TempDir())
	if err != nil || free < 0 {
		t.Fatalf("DiskStats 回落应成功: free=%d err=%v", free, err)
	}
}

func TestAccessorsAndForTestHooks(t *testing.T) {
	t.Parallel()
	// VolumeCacheInfoExtra：零值与有值。
	var info volumeCacheInfo
	if info.VolumeCacheInfoExtra() != nil {
		t.Fatal("零值 info 的 extra 应 nil")
	}
	extra := map[string]any{"cache": map[string]any{"enabled": true, "pool": "p"}}
	info.extra = extra
	if got := info.VolumeCacheInfoExtra(); len(got) != 1 {
		t.Fatalf("VolumeCacheInfoExtra 应返回同一 extra: %+v", got)
	}

	// VolumeCacheExtra：合法 / 缺 cache 段 / 类型非法。
	ex, ok, err := VolumeCacheExtra("ext", extra)
	if err != nil || !ok || !ex.Enabled || ex.Pool != "p" {
		t.Fatalf("VolumeCacheExtra 合法解析不符: %+v ok=%v err=%v", ex, ok, err)
	}
	if _, ok, err := VolumeCacheExtra("ext", map[string]any{}); ok || err != nil {
		t.Fatalf("缺 cache 段应 ok=false nil: ok=%v err=%v", ok, err)
	}
	if _, _, err := VolumeCacheExtra("ext", map[string]any{"cache": "not-a-map"}); err == nil {
		t.Fatal("cache 段类型非法应报错")
	}

	// SetDeps 与测试钩子。
	s := &Service{}
	s.SetDeps(Deps{SettingsStateDir: func() string { return "/tmp/settings" }})
	if s.settingsStateDir() != "/tmp/settings" {
		t.Fatalf("SetDeps 后 settingsStateDir=%q", s.settingsStateDir())
	}
	if p := s.CipherPrefixesProviderForTest("vol1"); p == nil {
		t.Fatal("CipherPrefixesProviderForTest 应返回非 nil 函数")
	}
	s.MarkCipherSourceForTest("wrapper1", "vol1", "pre/")
	prefixes := s.CipherPrefixesForTest("vol1")
	if len(prefixes) != 1 || prefixes[0] != "pre" {
		t.Fatalf("MarkCipherSourceForTest 后前缀=%v want [pre]", prefixes)
	}
	if prov := s.CipherPrefixesProviderForTest("vol1"); len(prov()) != 1 || prov()[0] != "pre" {
		t.Fatalf("CipherPrefixesProviderForTest 应返回已登记前缀: %v", prov())
	}
	if volName, running, known := s.VerifyBindingForTest("no-such-pool"); volName != "" || running || known {
		t.Fatalf("VerifyBindingForTest 未知池应零值: %q %v %v", volName, running, known)
	}
	if h := s.CacheSettingsRoutesForTest(); h == nil {
		t.Fatal("CacheSettingsRoutesForTest 应返回非 nil handler")
	}
	var nilSvc *Service
	nilSvc.Disable()
}
