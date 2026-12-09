// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/uservolume"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
	"github.com/cocomhub/sproxy/pkg/volume/capacity"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// TestCacheSettings_DisabledPoolHasNoSection 池不可用（已关闭/重建失败/他进程占用）时，
// 该卷没有可控制的缓存对象 ⇒ 不暴露 cache 分区，PUT 映射 405（而非伪成功）。
func TestCacheSettings_DisabledPoolHasNoSection(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	h := newCacheOpsHandlers(t, w)
	ctx := settingsCtx("boss", string(accesskey.RoleAdmin))
	mux := settingsRoutes(h)

	rr := doSettingsReq(t, mux, ctx, http.MethodGet, "/api/volumes/ext/settings", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET = %d body=%s", rr.Code, rr.Body.String())
	}
	var got struct {
		Settings []registry.VolumeSettings `json:"settings"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("解析: %v", err)
	}
	for _, s := range got.Settings {
		if s.Key == cacheSettingsSection {
			t.Fatalf("池不可用时不应暴露 cache 分区：%+v", s)
		}
	}
	if rr = doSettingsReq(t, mux, ctx, http.MethodPut, "/api/volumes/ext/settings/cache", []byte(`{"enabled":true}`)); rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("池不可用时 PUT = %d, want 405", rr.Code)
	}
}

// TestCacheSettings_LazyBindLocalFallback 未显式绑定 store 时，首次读写设置应惰性绑定
// 本地兜底持久化（默认单机部署路径）并允许写入。
func TestCacheSettings_LazyBindLocalFallback(t *testing.T) {
	t.Parallel()
	w, cfs := newCacheOpsFixture(t, nil)
	h := newCacheOpsHandlers(t, w)
	root := t.TempDir()
	var cfgPtr atomic.Pointer[Config]
	cfgPtr.Store(&Config{StorageRoot: root})
	h.cfgPtr = &cfgPtr
	ctx := settingsCtx("boss", string(accesskey.RoleAdmin))
	mux := settingsRoutes(h)

	rr := doSettingsReq(t, mux, ctx, http.MethodGet, "/api/volumes/ext/settings", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET = %d body=%s", rr.Code, rr.Body.String())
	}
	var got struct {
		Settings []registry.VolumeSettings `json:"settings"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("解析: %v", err)
	}
	found := false
	for _, s := range got.Settings {
		if s.Key == cacheSettingsSection {
			found = true
			if s.ReadOnly {
				t.Fatal("本地兜底 store 可用时分区不应只读")
			}
		}
	}
	if !found {
		t.Fatal("缺少 cache 分区")
	}
	if rr = doSettingsReq(t, mux, ctx, http.MethodPut, "/api/volumes/ext/settings/cache", []byte(`{"enabled":false}`)); rr.Code != http.StatusOK {
		t.Fatalf("PUT = %d body=%s", rr.Code, rr.Body.String())
	}
	if cfs.Enabled() {
		t.Fatal("惰性绑定路径的写入也应热生效")
	}
	// 持久化落到 <storage_root>/state/volume-settings（与后端分区同一兜底目录）。
	if _, err := os.Stat(filepath.Join(root, "state", "volume-settings", "volume_policy", "cache", "ext.json")); err != nil {
		t.Fatalf("缓存开关未落盘: %v", err)
	}
}

// TestCacheSettings_NotDeclaredVolumeHasNoSection 未声明缓存池的卷不暴露 cache 分区。
func TestCacheSettings_NotDeclaredVolumeHasNoSection(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	h := newCacheOpsHandlers(t, w)
	w.BindSettingsStore(registry.NewStateSettingsStore(localStateStoreForTest(t)))
	ctx := settingsCtx("boss", string(accesskey.RoleAdmin))
	rr := doSettingsReq(t, settingsRoutes(h), ctx, http.MethodGet, "/api/volumes/main/settings", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET settings = %d", rr.Code)
	}
	var got struct {
		Settings []registry.VolumeSettings `json:"settings"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("解析: %v", err)
	}
	for _, s := range got.Settings {
		if s.Key == cacheSettingsSection {
			t.Fatalf("未声明缓存池的卷不应有 cache 分区：%+v", s)
		}
	}
}

// TestCacheSettings_PrivateVolumeWithoutPersistExposesSectionButDeniesContent 私密卷未
// persist_private 时**仍暴露 cache 分区**（装饰器恒存在，密文前缀在请求期实时判定，
// Important-2）——但分区可用不等於内容会被缓存：策略对私有上下文的明文路径恒 nocache，
// 只有显式 persist_private 或运行期登记的密文前缀子树才放行。
func TestCacheSettings_PrivateVolumeWithoutPersistExposesSectionButDeniesContent(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *Config) {
		cfg.Volumes = append(cfg.Volumes, VolumeConfig{
			Name: "priv", Type: "webdav", Extra: cacheWiringExtra(false),
		})
	})
	h := newCacheOpsHandlers(t, w)
	// 把 priv 加进卷集合（权限门按 volSet.All 可见性判定）。
	if err := h.volSet.AddExternalVolume(volume.Volume{Name: "priv", Type: "webdav"}, &extBackend{
		fs: &extFS{files: map[string]string{}},
	}); err != nil {
		t.Fatalf("AddExternalVolume: %v", err)
	}
	w.BindSettingsStore(registry.NewStateSettingsStore(localStateStoreForTest(t)))
	rr := doSettingsReq(t, settingsRoutes(h), settingsCtx("boss", string(accesskey.RoleAdmin)),
		http.MethodGet, "/api/volumes/priv/settings", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET = %d body=%s", rr.Code, rr.Body.String())
	}
	view := findCacheSection(t, rr.Body.Bytes())
	if !view.Enabled || view.Baseline.PersistPrivate {
		t.Fatalf("私密卷基线回显不符: %+v", view)
	}
	policy, err := w.PolicyForForTest(cacheWiringTestPool, "priv", false, w.CipherPrefixesProviderForTest("priv"))
	if err != nil {
		t.Fatalf("policyFor: %v", err)
	}
	if d := policy.Decide("alice/user/plain.bin", 10, cache.EntryContext{Private: true}); d.Action != cache.ActionNoCache {
		t.Errorf("未 persist_private 的私密卷不得缓存明文，got %v", d.Action)
	}
}

// TestCacheSettings_RoundTripAndEffectiveSource 锁定 `cache` 分区的 GET/PUT 闭环。
func TestCacheSettings_RoundTripAndEffectiveSource(t *testing.T) {
	t.Parallel()
	w, cfs := newCacheOpsFixture(t, nil)
	h := newCacheOpsHandlers(t, w)
	w.BindSettingsStore(registry.NewStateSettingsStore(localStateStoreForTest(t)))

	ctx := settingsCtx("boss", string(accesskey.RoleAdmin))
	mux := settingsRoutes(h)

	// ① 基线来源：声明式 enabled 缺省 = 开启。
	rr := doSettingsReq(t, mux, ctx, http.MethodGet, "/api/volumes/ext/settings", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET settings = %d body=%s", rr.Code, rr.Body.String())
	}
	view := findCacheSection(t, rr.Body.Bytes())
	if !view.Enabled || view.EffectiveSource != "baseline" {
		t.Fatalf("基线回显 = %+v, want enabled/baseline", view)
	}
	if view.Baseline.Pool != cacheWiringTestPool || !view.Baseline.PersistPrivate {
		t.Fatalf("基线字段 = %+v", view.Baseline)
	}
	if !cfs.Enabled() {
		t.Fatal("声明式基线开启时装饰器应处于开启状态")
	}

	// ② 运行期关闭：落盘 + 热生效 + effective_source=runtime。
	rr = doSettingsReq(t, mux, ctx, http.MethodPut, "/api/volumes/ext/settings/cache", []byte(`{"enabled":false}`))
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT cache = %d body=%s", rr.Code, rr.Body.String())
	}
	var put struct {
		Success bool  `json:"success"`
		Version int64 `json:"version"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &put); err != nil || !put.Success || put.Version != 1 {
		t.Fatalf("PUT 回包 = %s (err=%v)", rr.Body.String(), err)
	}
	if cfs.Enabled() {
		t.Fatal("运行期关闭应立即作用到装饰器")
	}
	rr = doSettingsReq(t, mux, ctx, http.MethodGet, "/api/volumes/ext/settings", nil)
	view = findCacheSection(t, rr.Body.Bytes())
	if view.Enabled || view.EffectiveSource != "runtime" || view.Version != 1 {
		t.Fatalf("运行期回显 = %+v", view)
	}

	// ③ 重新开启：版本递增，装饰器恢复。
	rr = doSettingsReq(t, mux, ctx, http.MethodPut, "/api/volumes/ext/settings/cache", []byte(`{"enabled":true}`))
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT cache(on) = %d body=%s", rr.Code, rr.Body.String())
	}
	if !cfs.Enabled() {
		t.Fatal("重新开启应作用到装饰器")
	}

	// ④ 非法载荷 400 / 未知卷 404。
	if rr = doSettingsReq(t, mux, ctx, http.MethodPut, "/api/volumes/ext/settings/cache", []byte(`{}`)); rr.Code != http.StatusBadRequest {
		t.Fatalf("缺 enabled = %d, want 400", rr.Code)
	}
	if rr = doSettingsReq(t, mux, ctx, http.MethodPut, "/api/volumes/ext/settings/cache", []byte(`{"enabled":true,"x":1}`)); rr.Code != http.StatusBadRequest {
		t.Fatalf("未知字段 = %d, want 400", rr.Code)
	}
}

// TestExternalDelete_PurgesAwaitingUploadCache 锁定任务 13 第 2 轮 I2：**用户显式删除**（外部卷硬删
// 接缝）成功后必须对同一坐标 force purge——否则 `awaiting_upload` 仍被 Stat 合成/OpenRead 命中
// （用户以为删了却仍可读），补传还会把已删除对象回写（删除后复活）。
//
// 对照（同一接缝）：远端删除**失败**时不得清本地副本（唯一副本不能丢）。
// 「调用方写失败自清」走的是裸 FS `Delete`（pkg/transfer / pkg/cloud），不经本接缝——
// 其保留 awaiting_upload 的语义由 cache 包 `TestDelete_KeepsAwaitingUpload` 锁定。
func TestExternalDelete_PurgesAwaitingUploadCache(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// ① 用户删除成功 ⇒ awaiting_upload 清除。
	fs := newOpsFS()
	h, _ := newOpsEnv(t, fs)
	w, _ := newCacheOpsFixture(t, nil)
	h.cacheWiring = w
	h.wireUserVolumeView()
	pool := w.PoolByName(cacheWiringTestPool)
	if pool == nil {
		t.Fatal("缓存池未打开")
	}
	const key = "alice/user/f.bin"
	fs.put(key, "hello")
	ref := cache.EntryRef{Owner: "alice", Volume: "ext", Path: key}
	// 前缀边界：对象存储里 `f.bin` 与 `f.bin/child` 可以是两个不同对象。缓存里整文件条目
	// （`alice/user/f.bin`）与子路径的**窗口部分条目**（`.sproxy-parts/alice/user/f.bin/child…`）
	// 可以共存（物理布局不冲突），因此这条前置能真正区分前缀语义与对象精确语义。
	sibling := cache.EntryRef{
		Owner: "alice", Volume: "ext", Path: key + "/child",
		Part: &cache.Part{Window: 0, Off: 0, End: 4 << 20},
	}
	storeCacheAwaitingUpload(t, pool, ref, []byte("hello"))
	storeCacheEntry(t, pool, sibling, []byte("sib"), cache.StateClean)

	ops := externalVolumeOps{h: h}
	if ok, err := ops.ExternalDelete(ctx, "alice", "ext", "f.bin", ""); !ok || err != nil {
		t.Fatalf("ExternalDelete=(%v,%v)", ok, err)
	}
	if fs.has(key) {
		t.Fatal("远端对象应已删除")
	}
	if _, ok := pool.Lookup(ref); ok {
		t.Fatal("用户显式删除成功后必须清除 awaiting_upload（否则可读并会被补传复活）")
	}
	if _, ok := pool.Lookup(sibling); !ok {
		t.Fatal("对象精确失效不得误伤同前缀的其它对象（f.bin/child）")
	}
	// 「不可再读」：删除后既不得合成存在性，也不得再从缓存打开该路径。
	cfs := w.CachedFSForTest("ext")
	if cfs == nil {
		t.Fatal("fixture 应装配缓存装饰器")
	}
	if e, serr := cfs.Stat(ctx, key); serr != nil || e != nil {
		t.Fatalf("删除后不得再合成该文件的存在性：%+v err=%v", e, serr)
	}
	if rc, rerr := cfs.OpenRead(ctx, key); rerr == nil {
		_ = rc.Close()
		t.Fatal("用户删除后不得再从缓存读到本地副本")
	}

	// ② 远端删除失败 ⇒ 保留 awaiting_upload。
	fs2 := newOpsFS()
	h2, _ := newOpsEnv(t, fs2)
	w2, _ := newCacheOpsFixture(t, nil)
	h2.cacheWiring = w2
	pool2 := w2.PoolByName(cacheWiringTestPool)
	if pool2 == nil {
		t.Fatal("缓存池未打开")
	}
	const key2 = "alice/user/g.bin"
	fs2.put(key2, "hello")
	fs2.deleteErr[key2] = errors.New("远端 IO 失败")
	ref2 := cache.EntryRef{Owner: "alice", Volume: "ext", Path: key2}
	storeCacheAwaitingUpload(t, pool2, ref2, []byte("hello"))

	if ok, err := (externalVolumeOps{h: h2}).ExternalDelete(ctx, "alice", "ext", "g.bin", ""); ok || err == nil {
		t.Fatalf("远端删除失败应返回错误，got (%v,%v)", ok, err)
	}
	if _, ok := pool2.Lookup(ref2); !ok {
		t.Fatal("远端删除失败时必须保留 awaiting_upload（唯一本地副本）")
	}
}

// TestExternalRemoveDir_PurgesDirectoryCache 锁定任务 13 第 3 轮：用户显式 `rmdir force=true`
// 成功后，目录前缀下的缓存条目（含 awaiting_upload）必须强清——否则子对象仍可被 Stat/OpenRead 命中，
// 补传还会把已删除内容回写。前缀边界（`dir` 与 `dirish`）不得误伤。
func TestExternalRemoveDir_PurgesDirectoryCache(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fs := newOpsFS()
	fs.mkdir("alice/user/dir")
	fs.put("alice/user/dir/a.bin", "a")
	h, _ := newOpsEnv(t, fs)
	w, _ := newCacheOpsFixture(t, nil)
	h.cacheWiring = w
	h.wireUserVolumeView()
	pool := w.PoolByName(cacheWiringTestPool)
	if pool == nil {
		t.Fatal("缓存池未打开")
	}
	inside := cache.EntryRef{Owner: "alice", Volume: "ext", Path: "alice/user/dir/a.bin"}
	outside := cache.EntryRef{Owner: "alice", Volume: "ext", Path: "alice/user/dirish.txt"}
	storeCacheAwaitingUpload(t, pool, inside, []byte("a"))
	storeCacheAwaitingUpload(t, pool, outside, []byte("z"))

	ok, err := (externalVolumeOps{h: h}).ExternalRemoveDir(ctx, "alice", "ext", "dir", true)
	if !ok || err != nil {
		t.Fatalf("ExternalRemoveDir=(%v,%v)", ok, err)
	}
	if fs.has("alice/user/dir/a.bin") {
		t.Fatal("目录及子对象应已删除")
	}
	if _, ok := pool.Lookup(inside); ok {
		t.Fatal("用户显式删目录后其下 awaiting_upload 必须清除（否则可读并会被补传复活）")
	}
	if _, ok := pool.Lookup(outside); !ok {
		t.Fatal("前缀边界（dirish.txt）不得被误伤")
	}
}

// TestPresignComplete_409StillInvalidates 登记失败（size 与实测不符 ⇒ 409）时同样失效：
// 客户端已真实覆盖对象存储内容，本地缓存同样是旧副本（M4）。
func TestPresignComplete_409StillInvalidates(t *testing.T) {
	t.Parallel()
	typ := fmt.Sprintf("cache-presign-409-%d", time.Now().UnixNano())
	shared := &fakeUserVolBackend{}
	registry.RegisterBackend(typ, func(_ context.Context, _ volume.Volume) (registry.ExternalBackend, error) {
		return shared, nil
	})
	t.Cleanup(func() { registry.UnregisterBackendForTest(typ) })

	cfg := Default()
	cfg.StorageRoot = t.TempDir()
	cfg.Volumes = []VolumeConfig{
		{Name: "main", Root: cfg.StorageRoot},
		{Name: "ext", Type: typ, DirectLink: true, Extra: cacheWiringExtra(true)},
	}
	cfg.CachePools = []config.CachePoolConfig{{
		Name:     cacheWiringTestPool,
		Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}},
	}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("cfg.Validate: %v", err)
	}
	h := buildVolSetHandlers(t, cfg)
	h.wireBackup()
	h.wireVersioning()
	h.wireVolumeExport()
	h.wireUserVolumeView()
	w, _ := newCacheOpsFixture(t, func(c *Config) { c.StorageRoot = cfg.StorageRoot })
	h.cacheWiring = w
	h.wireUserVolumeView()
	t.Cleanup(func() { _ = w.Close() })

	const rel = "dir/a.bin"
	fsPath := "anonymous/user/" + rel
	shared.FS().(*extFS).files[fsPath] = "new!" // 实测 4 字节
	pool := w.PoolByName(cacheWiringTestPool)
	ref := cache.EntryRef{Owner: "anonymous", Volume: "ext", Path: fsPath}
	handle, err := pool.BeginWrite(ref, 4)
	if err != nil {
		t.Fatalf("BeginWrite: %v", err)
	}
	if _, werr := handle.Write([]byte("old!")); werr != nil {
		t.Fatalf("Write: %v", werr)
	}
	if cerr := handle.Commit(4, cache.StateClean); cerr != nil {
		t.Fatalf("Commit: %v", cerr)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/backends/{type}/presign/complete", h.ensureBackendsService().PresignCompleteHandler)
	sha := strings.Repeat("a", 64)
	// 声明 size=9（与实测 4 不符）⇒ 409，但缓存仍必须失效。
	req := httptest.NewRequest(http.MethodPost,
		"/api/backends/"+typ+"/presign/complete?path="+rel+"&size=9&sha256="+sha, nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("size 不符应 409, got %d body=%s", rec.Code, rec.Body.String())
	}
	if _, ok := pool.Lookup(ref); ok {
		t.Fatal("登记失败（409）时同样必须失效缓存（直传已真实覆盖远端内容）")
	}
}

// TestPresignComplete_RealChainInvalidates 经**真实装饰链**驱动 presign complete：
// 登记成功后，同一路径的缓存条目必须失效（改坏调用点必红：见上一条对键空间的锁定）。
func TestPresignComplete_RealChainInvalidates(t *testing.T) {
	t.Parallel()
	// unique backend type：注册闭包的 fs 由本用例独占（直传对象在 anonymous/user/dir/a.bin）。
	typ := fmt.Sprintf("cache-presign-chain-%d", time.Now().UnixNano())
	shared := &fakeUserVolBackend{}
	registry.RegisterBackend(typ, func(_ context.Context, _ volume.Volume) (registry.ExternalBackend, error) {
		return shared, nil
	})
	t.Cleanup(func() { registry.UnregisterBackendForTest(typ) })

	cfg := Default()
	cfg.StorageRoot = t.TempDir()
	cfg.Volumes = []VolumeConfig{
		{Name: "main", Root: cfg.StorageRoot},
		{Name: "ext", Type: typ, DirectLink: true, Extra: cacheWiringExtra(true)},
	}
	cfg.CachePools = []config.CachePoolConfig{{
		Name:     cacheWiringTestPool,
		Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}},
	}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("cfg.Validate: %v", err)
	}
	h := buildVolSetHandlers(t, cfg)
	h.wireBackup()
	h.wireVersioning()
	h.wireVolumeExport()
	h.wireUserVolumeView()
	w, _ := newCacheOpsFixture(t, func(c *Config) { c.StorageRoot = cfg.StorageRoot })
	h.cacheWiring = w
	h.wireUserVolumeView()
	t.Cleanup(func() { _ = w.Close() })

	const rel = "dir/a.bin"
	fsPath := "anonymous/user/" + rel
	// 直传对象已存在（presign complete 的存在性 + size 校验）。
	shared.FS().(*extFS).files[fsPath] = "new!"
	pool := w.PoolByName(cacheWiringTestPool)
	if pool == nil {
		t.Fatal("池未打开")
	}
	ref := cache.EntryRef{Owner: "anonymous", Volume: "ext", Path: fsPath}
	handle, err := pool.BeginWrite(ref, 4)
	if err != nil {
		t.Fatalf("BeginWrite: %v", err)
	}
	if _, werr := handle.Write([]byte("old!")); werr != nil {
		t.Fatalf("Write: %v", werr)
	}
	if cerr := handle.Commit(4, cache.StateClean); cerr != nil {
		t.Fatalf("Commit: %v", cerr)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/backends/{type}/presign/complete", h.ensureBackendsService().PresignCompleteHandler)
	sha := strings.Repeat("a", 64)
	req := httptest.NewRequest(http.MethodPost,
		"/api/backends/"+typ+"/presign/complete?path="+rel+"&size=4&sha256="+sha, nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("complete = %d body=%s", rec.Code, rec.Body.String())
	}
	if _, ok := pool.Lookup(ref); ok {
		t.Fatal("presign complete 后同路径缓存条目必须失效（真实调用点）")
	}
}

// TestPresignInvalidateTarget_KeySpace 锁定失效目标的键空间：必须是 `<owner>/user/<rel>`
// （与缓存条目路径/读路径同源）。传入 `user/<rel>`、裸 `rel` 或跨 owner 键必须报错——
// 否则失效落空、旧副本继续被命中（改坏调用点的 `path` → `rel` 会在这里被抓到）。
func TestPresignInvalidateTarget_KeySpace(t *testing.T) {
	t.Parallel()
	good, err := presignInvalidateTarget("alice", "alice/user/dir/a.bin")
	if err != nil || good != "alice/user/dir/a.bin" {
		t.Fatalf("合法目标 = (%q, %v)", good, err)
	}
	for _, bad := range []string{
		"user/dir/a.bin",        // 少 owner 段（presignRemoteRel 的形态）
		"dir/a.bin",             // 裸 rel
		"bob/user/dir/a.bin",    // 跨 owner
		"alice/user/",           // 空 rel
		"alice/user",            // 无尾部分隔
		"alice/userX/dir/a.bin", // 前缀近似但不是段边界
	} {
		if _, berr := presignInvalidateTarget("alice", bad); berr == nil {
			t.Errorf("非法目标 %q 应报错（键空间漂移会让失效落空）", bad)
		}
	}
}

// TestUserVolumeCreate_DuplicateKeepsVerifyWorker 重名建卷（409）不得停掉既有卷的核对
// worker（审查 I-1）：旧链路装饰→store.Create 失败→cacheForgetVolume→重估见 0 卷而停，
// 但既有卷仍存活且无重启路径 ⇒ unverified 永不收敛。
func TestUserVolumeCreate_DuplicateKeepsVerifyWorker(t *testing.T) {
	// sproxy:serial: 走真实装配（install 进程级 FS 装饰器）验证建卷链路，无法并行。
	registerUserVolTestBackend()
	cfg := Default()
	cfg.StorageRoot = t.TempDir()
	cfg.Volumes = []VolumeConfig{{Name: "main", Root: cfg.StorageRoot}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("cfg.Validate: %v", err)
	}
	h := buildVolSetHandlers(t, cfg)
	h.wireBackup()
	h.wireVersioning()
	h.wireVolumeExport()
	h.wireUserVolumeView()
	w := newCacheWiringFixture(t, func(c *Config) { c.StorageRoot = cfg.StorageRoot })
	h.cacheWiring = w
	h.wireUserVolumeView()
	h.SetUserVolumeStore(uservolume.New(cfg.StorageRoot))
	t.Cleanup(func() {
		capacity.SetFSDecorator(nil)
		_ = w.Close()
	})
	w.Install() // 建卷链路经 capacity.WrapStorageVolume 才会真正装饰
	// 用户卷专用池（声明集合为空）：装饰后即应启动核对。
	w.StartVerify(&stubVerifyViews{view: &extFS{files: map[string]string{}}})

	mux := userVolWrap(h, "alice")
	body := `{"name":"uvdup","type":"` + userVolumeTestType + `","extra":{"cache":{"pool":"` +
		cacheWiringTestPool + `","persist_private":true}}}`
	post := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/volumes/user", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	if rec := post(); rec.Code != http.StatusOK {
		t.Fatalf("首次建卷 = %d body=%s", rec.Code, rec.Body.String())
	}
	pool := w.PoolByName(cacheWiringTestPool)
	if pool == nil || !pool.VerifyRunning() {
		t.Fatal("前置：建卷后核对 worker 应已启动")
	}
	before := w.CachedFSForTest("uvdup")
	if before == nil {
		t.Fatal("前置：建卷后应有缓存装饰器")
	}

	// 重名建卷 ⇒ 409，且既有卷的 worker/装饰器不得被替换或停掉。
	if rec := post(); rec.Code != http.StatusConflict {
		t.Fatalf("重名建卷 = %d, want 409 body=%s", rec.Code, rec.Body.String())
	}
	if !pool.VerifyRunning() {
		t.Fatal("重名建卷失败后既有卷的核对 worker 必须仍在运行（否则 unverified 永不收敛）")
	}
	if got := w.CachedFSForTest("uvdup"); got != before {
		t.Fatal("重名建卷失败不得替换既有卷的缓存装饰器（liveCFS）")
	}
	if _, ok := w.VolumeInfo("uvdup"); !ok {
		t.Fatal("重名建卷失败不得清掉既有卷的缓存事实")
	}
}

// TestUserVolumeCreate_NonDuplicateFailureRollsBack 非重名失败（如磁盘/序列化错误）
// 必须撤销装饰期登记的卷事实：否则幻影卷会让同池从 1 卷算成 2 卷并停掉合法卷的核对
// （审查第 4 轮：回滚不能对所有错误都跳过）。
func TestUserVolumeCreate_NonDuplicateFailureRollsBack(t *testing.T) {
	// sproxy:serial: 走真实装配（install 进程级 FS 装饰器）+ 建卷 handler，无法并行。
	registerUserVolTestBackend()
	cfg := Default()
	cfg.StorageRoot = t.TempDir()
	cfg.Volumes = []VolumeConfig{{Name: "main", Root: cfg.StorageRoot}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("cfg.Validate: %v", err)
	}
	h := buildVolSetHandlers(t, cfg)
	h.wireBackup()
	h.wireVersioning()
	h.wireVolumeExport()
	h.wireUserVolumeView()
	store := uservolume.New(cfg.StorageRoot)
	w := newCacheWiringFixture(t, func(c *Config) { c.StorageRoot = cfg.StorageRoot })
	h.cacheWiring = w
	h.wireUserVolumeView()
	h.SetUserVolumeStore(store)
	t.Cleanup(func() {
		capacity.SetFSDecorator(nil)
		_ = w.Close()
	})
	w.Install()
	w.StartVerify(&stubVerifyViews{view: &extFS{files: map[string]string{}}})

	mux := userVolWrap(h, "alice")
	bodyFor := func(name string) string {
		return `{"name":"` + name + `","type":"` + userVolumeTestType + `","extra":{"cache":{"pool":"` +
			cacheWiringTestPool + `","persist_private":true}}}`
	}
	post := func(name string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/volumes/user", strings.NewReader(bodyFor(name)))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	if rec := post("uv-ok"); rec.Code != http.StatusOK {
		t.Fatalf("建 uv-ok = %d body=%s", rec.Code, rec.Body.String())
	}
	pool := w.PoolByName(cacheWiringTestPool)
	if pool == nil || !pool.VerifyRunning() {
		t.Fatal("前置：uv-ok 的核对 worker 应已启动")
	}

	// 注入「非重名」存储失败（MkdirAll/Marshal 失败的等价替身）。
	store.SetCreateFailHook(func(_, name string) error {
		if name == "uv-bad" {
			return errors.New("注入的存储写入失败")
		}
		return nil
	})
	if rec := post("uv-bad"); rec.Code != http.StatusConflict {
		t.Fatalf("注错建卷 = %d body=%s", rec.Code, rec.Body.String())
	}
	if _, ok := w.VolumeInfo("uv-bad"); ok {
		t.Fatal("非重名失败必须撤销幻影卷事实（否则同池多算一卷）")
	}
	if w.CachedFSForTest("uv-bad") != nil {
		t.Fatal("非重名失败必须撤销幻影装饰器（liveCFS）")
	}
	if !pool.VerifyRunning() {
		t.Fatal("非重名失败回滚后，合法卷 uv-ok 的核对 worker 必须仍在运行")
	}
}
