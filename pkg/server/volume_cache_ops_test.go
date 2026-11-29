// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// volume_cache_ops_test.go 钉住任务 12b 的装配层运维面：
//
//   - settings 分区 `cache` 的回显（声明式基线 + 运行期覆盖 + effective_source）；
//   - 运行期开关经 `PUT .../settings/cache` 生效（关闭 ⇒ 不产生新条目，不删旧条目）；
//   - 直传完成后按路径失效缓存；
//   - 核对 worker 的生命周期（StartVerify/StopVerify 与「无卷维度不启动」的显式取舍）；
//   - 多卷共池运行期止血守卫（同池第二个启用卷返回 raw，只 Warn 一次）；
//   - 动态盘 SetAvailable（探测失败保持未知）。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/state"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
	"github.com/cocomhub/sproxy/pkg/volume/capacity"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// newCacheOpsHandlers 构造带卷集合（main + ext）的最小 Handlers（设置面权限门需要）。
func newCacheOpsHandlers(t *testing.T, w *cacheWiring) *Handlers {
	t.Helper()
	vs := registry.NewSet(
		[]volume.Volume{
			{Name: "main"},
			{Name: "ext", Type: "webdav", DirectLink: true},
		},
		map[string]*storage.Root{},
		nil, nil, "main",
	)
	t.Cleanup(func() { _ = vs.Close() })
	return &Handlers{cacheWiring: w, logger: testLogger(), auditLogger: testLogger(), volSet: vs}
}

// localStateStoreForTest 返回独立的本地 StateStore（避免用例间共享持久化状态）。
func localStateStoreForTest(t *testing.T) state.StateStore {
	t.Helper()
	return state.NewLocalStateStore(t.TempDir(), testLogger())
}

// newCacheOpsFixture 构造带真实池 + 一条真实 CachedFS 的 wiring（外部卷 ext）。
//
// 返回的 cfs 是 `decorate` 实际装配出的装饰器——运行期开关/失效断言都应作用于它
// （而不是另建一个实例）。
func newCacheOpsFixture(t *testing.T, mutate func(*Config)) (*cacheWiring, *cache.CachedFS) {
	t.Helper()
	w := newCacheWiringFixture(t, func(cfg *Config) {
		cfg.Volumes = append(cfg.Volumes, VolumeConfig{
			Name: "ext", Type: "webdav", DirectLink: true, Extra: cacheWiringExtra(true),
		})
		if mutate != nil {
			mutate(cfg)
		}
	})
	raw := &extFS{files: map[string]string{"alice/user/a.bin": "hello"}}
	decorated := w.decorate("ext", raw)
	cfs, ok := decorated.(*cache.CachedFS)
	if !ok {
		t.Fatalf("ext 应被缓存装饰，got %T", decorated)
	}
	return w, cfs
}

// TestCacheSettings_RoundTripAndEffectiveSource 锁定 `cache` 分区的 GET/PUT 闭环。
func TestCacheSettings_RoundTripAndEffectiveSource(t *testing.T) {
	t.Parallel()
	w, cfs := newCacheOpsFixture(t, nil)
	h := newCacheOpsHandlers(t, w)
	w.bindSettingsStore(registry.NewStateSettingsStore(localStateStoreForTest(t)))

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

// TestCacheSettings_VersionConflict 锁定 CAS 冲突映射 409。
func TestCacheSettings_VersionConflict(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	h := newCacheOpsHandlers(t, w)
	store := &conflictSettingsStore{}
	w.bindSettingsStore(store)
	ctx := settingsCtx("boss", string(accesskey.RoleAdmin))
	rr := doSettingsReq(t, settingsRoutes(h), ctx, http.MethodPut,
		"/api/volumes/ext/settings/cache", []byte(`{"enabled":false}`))
	if rr.Code != http.StatusConflict {
		t.Fatalf("CAS 冲突 = %d, want 409 body=%s", rr.Code, rr.Body.String())
	}
}

// TestCacheSettings_NotDeclaredVolumeHasNoSection 未声明缓存池的卷不暴露 cache 分区。
func TestCacheSettings_NotDeclaredVolumeHasNoSection(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	h := newCacheOpsHandlers(t, w)
	w.bindSettingsStore(registry.NewStateSettingsStore(localStateStoreForTest(t)))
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

// TestDynamicToggle_DisableStopsCacheWrites 关闭后经**真实装饰器**读文件：不产生条目。
func TestDynamicToggle_DisableStopsCacheWrites(t *testing.T) {
	t.Parallel()
	w, cfs := newCacheOpsFixture(t, nil)
	w.bindSettingsStore(registry.NewStateSettingsStore(localStateStoreForTest(t)))
	if !cfs.Enabled() {
		t.Fatal("前置：装饰器应开启")
	}
	if ok := w.setCacheEnabled("ext", false); !ok {
		t.Fatal("setCacheEnabled 应命中已装配的装饰器")
	}
	pool := w.pool(cacheWiringTestPool)
	if pool == nil {
		t.Fatal("池未打开")
	}
	// 关闭后读：内容来自 inner（extFS），不得产生缓存条目。
	rc, err := cfs.OpenRead(t.Context(), "alice/user/a.bin")
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	defer func() { _ = rc.Close() }()
	ref := cache.EntryRef{Owner: "alice", Volume: "ext", Path: "alice/user/a.bin"}
	if _, ok := pool.Lookup(ref); ok {
		t.Fatal("关闭后不得回填缓存条目")
	}
}

// TestPresignCompleteInvalidatesCachePath 直传完成必须失效该路径（否则读到旧副本）。
func TestPresignCompleteInvalidatesCachePath(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	h := newCacheOpsHandlers(t, w)
	pool := w.pool(cacheWiringTestPool)
	if pool == nil {
		t.Fatal("池未打开")
	}
	ref := cache.EntryRef{Owner: "alice", Volume: "ext", Path: "alice/user/dir/a.bin"}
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
	if _, ok := pool.Lookup(ref); !ok {
		t.Fatal("前置：条目应已落缓存")
	}
	h.cacheInvalidatePath("ext", ref.Path)
	if _, ok := pool.Lookup(ref); ok {
		t.Fatal("直传完成后该路径的缓存条目必须失效")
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
	w, _ := newCacheOpsFixture(t, func(c *Config) { c.StorageRoot = cfg.StorageRoot })
	h.cacheWiring = w
	t.Cleanup(func() { _ = w.Close() })

	const rel = "dir/a.bin"
	fsPath := "anonymous/user/" + rel
	// 直传对象已存在（presign complete 的存在性 + size 校验）。
	shared.FS().(*extFS).files[fsPath] = "new!"
	pool := w.pool(cacheWiringTestPool)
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
	mux.HandleFunc("POST /api/backends/{type}/presign/complete", h.backendPresignCompleteHandler)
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
	w, _ := newCacheOpsFixture(t, func(c *Config) { c.StorageRoot = cfg.StorageRoot })
	h.cacheWiring = w
	t.Cleanup(func() { _ = w.Close() })

	const rel = "dir/a.bin"
	fsPath := "anonymous/user/" + rel
	shared.FS().(*extFS).files[fsPath] = "new!" // 实测 4 字节
	pool := w.pool(cacheWiringTestPool)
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
	mux.HandleFunc("POST /api/backends/{type}/presign/complete", h.backendPresignCompleteHandler)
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

// TestWiring_StartsAndStopsVerify 核对 worker 生命周期：单卷池启动、Close 停止。
func TestWiring_StartsAndStopsVerify(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	views := &stubVerifyViews{view: &extFS{files: map[string]string{}}}
	w.startVerify(views)
	w.mu.Lock()
	started := len(w.verifyPools)
	w.mu.Unlock()
	if started != 1 {
		t.Fatalf("单卷池应启动核对 worker，got %d", started)
	}
	pool := w.pool(cacheWiringTestPool)
	if pool == nil {
		t.Fatal("池未打开")
	}
	if !pool.VerifyRunning() {
		t.Fatal("启动后核对 worker 应真正运行")
	}
	w.stopVerify()
	w.mu.Lock()
	after := len(w.verifyPools)
	w.mu.Unlock()
	if after != 0 {
		t.Fatalf("stopVerify 后不应残留池登记，got %d", after)
	}
	if pool.VerifyRunning() {
		t.Fatal("stopVerify 后 worker 必须真正退出")
	}
	// 幂等：重复 stop 不 panic。
	w.stopVerify()
}

// TestWiring_ExplicitDisabledDecoratorStaysPresent `enabled: false` 仍是「纯透传」，
// 但装饰器必须**恒存在**（否则运行期无法开启而不重建装配链）。
func TestWiring_ExplicitDisabledDecoratorStaysPresent(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *Config) {
		cfg.Volumes = append(cfg.Volumes, VolumeConfig{
			Name: "off", Type: "webdav", DirectLink: true,
			Extra: map[string]any{"cache": map[string]any{"enabled": false, "pool": cacheWiringTestPool}},
		})
	})
	raw := &extFS{files: map[string]string{}}
	cfs, ok := w.decorate("off", raw).(*cache.CachedFS)
	if !ok {
		t.Fatal("显式关闭时装饰器仍应存在（运行期可再开启）")
	}
	if cfs.Enabled() {
		t.Fatal("显式 enabled:false 的初始状态应为关闭")
	}
}

// TestWiring_DeclarativeBaselineDefaultsOn 只写 pool（不写 enabled）或 `enabled: null`
// ＝声明式基线开启（null 与 YAML 空值同义，不得当成关闭）。
func TestWiring_DeclarativeBaselineDefaultsOn(t *testing.T) {
	t.Parallel()
	// 两个卷各用一个池：同一池只能被一个启用卷占用（多卷止血守卫）。
	const pool2 = "pool2"
	w := newCacheWiringFixture(t, func(cfg *Config) {
		cfg.CachePools = append(cfg.CachePools, config.CachePoolConfig{
			Name:     pool2,
			Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}},
		})
		cfg.Volumes = append(cfg.Volumes,
			VolumeConfig{
				Name: "on", Type: "webdav", DirectLink: true,
				Extra: map[string]any{"cache": map[string]any{"pool": cacheWiringTestPool}},
			},
			VolumeConfig{
				Name: "null-enabled", Type: "webdav", DirectLink: true,
				Extra: map[string]any{"cache": map[string]any{"pool": pool2, "enabled": nil}},
			},
		)
	})
	for _, name := range []string{"on", "null-enabled"} {
		raw := &extFS{files: map[string]string{}}
		cfs, ok := w.decorate(name, raw).(*cache.CachedFS)
		if !ok {
			t.Fatalf("%s：只写 pool 的声明式基线应被装饰", name)
		}
		if !cfs.Enabled() {
			t.Fatalf("%s：enabled 缺省/null 按「声明即开启」解释", name)
		}
	}
}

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

// TestWiring_VerifyStartsForDecoratedVolumes 每个池的**唯一**被装饰卷都启动核对
// （StatFunc 以 EntryRef 为参数、按 ref.Volume 路由到正确卷视图，I2）。
//
// 注：多卷共池已被运行期止血守卫拒绝（见 poolOccupiedByOtherVolume），故这里用两个池
// 各放一个卷表达「多个被装饰卷并存」。
func TestWiring_VerifyStartsForDecoratedVolumes(t *testing.T) {
	t.Parallel()
	const pool2 = "pool2"
	w := newCacheWiringFixture(t, func(cfg *Config) {
		cfg.CachePools = append(cfg.CachePools, config.CachePoolConfig{
			Name:     pool2,
			Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}},
		})
		cfg.Volumes = append(cfg.Volumes,
			VolumeConfig{Name: "e1", Type: "webdav", DirectLink: true, Extra: map[string]any{
				"cache": map[string]any{"enabled": true, "pool": cacheWiringTestPool, "persist_private": true},
			}},
			VolumeConfig{Name: "e2", Type: "webdav", DirectLink: true, Extra: map[string]any{
				"cache": map[string]any{"enabled": true, "pool": pool2, "persist_private": true},
			}},
		)
	})
	raw := &extFS{files: map[string]string{}}
	if _, ok := w.decorate("e1", raw).(*cache.CachedFS); !ok {
		t.Fatal("e1 应被装饰")
	}
	if _, ok := w.decorate("e2", raw).(*cache.CachedFS); !ok {
		t.Fatal("e2 应被装饰")
	}
	views := &stubVerifyViews{view: &extFS{files: map[string]string{}}}
	w.startVerify(views)
	for pool, want := range map[string]string{cacheWiringTestPool: "e1", pool2: "e2"} {
		if bound, running, _ := w.verifyBinding(pool); !running || bound != want {
			t.Fatalf("池 %q 的核对应启动并登记 %q（bound=%q running=%v）", pool, want, bound, running)
		}
		if p := w.pool(pool); p == nil || !p.VerifyRunning() {
			t.Fatalf("池 %q 的核对 worker 必须真正运行", pool)
		}
	}
}

// TestWiring_VerifyMultiVolumeRoutesByVolume 池内条目按 ref.Volume 路由到各自卷视图并升
// clean（旧实现无卷维度只能停核对，unverified 永不收敛）。
//
// 只装饰 uv-a：uv-b 的条目代表「历史条目/被多卷守卫跳过的卷」，核对仍须按条目所属卷
// 解析视图，绝不能用别的卷的远端事实判它。
func TestWiring_VerifyMultiVolumeRoutesByVolume(t *testing.T) {
	t.Parallel()
	store := NewUserVolumeStore(t.TempDir())
	for _, name := range []string{"uv-a", "uv-b"} {
		if err := store.Create("alice", UserVolume{
			Name: name, Owner: "alice", Type: "webdav", Extra: cacheWiringExtra(true),
		}); err != nil {
			t.Fatalf("Create %s: %v", name, err)
		}
	}
	w := newCacheWiringFixture(t, nil)
	w.bindUserVolumeStore(store)
	views := &stubVerifyViews{byVolume: map[string]*extFS{
		"uv-a": {files: map[string]string{"alice/user/a.bin": "aaaaa"}},
		"uv-b": {files: map[string]string{"alice/user/b.bin": "bbbbbbb"}},
	}}
	w.startVerify(views)
	if _, ok := w.decorate("uv-a", &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
		t.Fatal("uv-a 应被装饰")
	}
	pool := w.pool(cacheWiringTestPool)
	if pool == nil {
		t.Fatal("池未打开")
	}
	// 停掉装配期启动的后台 worker：本用例要确定性地手动驱动一轮核对并断言路由结果。
	pool.StopVerify()
	for _, e := range []cache.Entry{
		{Owner: "alice", Volume: "uv-a", Path: "alice/user/a.bin", Size: 5,
			State: cache.StateUnverified, Storage: 0, AccessAt: 1},
		{Owner: "alice", Volume: "uv-b", Path: "alice/user/b.bin", Size: 7,
			State: cache.StateUnverified, Storage: 0, AccessAt: 1},
	} {
		if err := pool.Commit(e); err != nil {
			t.Fatalf("Commit(%s/%s): %v", e.Volume, e.Path, err)
		}
	}
	stats, err := pool.VerifyOnce(t.Context(), 0, cacheVerifyStat(views))
	if err != nil {
		t.Fatalf("VerifyOnce: %v", err)
	}
	if stats.Checked != 2 || stats.Promoted != 2 || stats.Removed != 0 {
		t.Fatalf("两个卷的条目都应按各自视图核对并升 clean：%+v", stats)
	}
	for _, vol := range []string{"uv-a", "uv-b"} {
		vs, ok := pool.VolumeStatsOf(vol)
		if !ok || vs.Clean != 1 || vs.Unverified != 0 {
			t.Fatalf("%s 的条目应升 clean：%+v ok=%v", vol, vs, ok)
		}
	}
}

// TestWiring_VerifyUsesDecoratedSet 判据是「实际被装饰卷」而非声明集合：同池声明了
// **未开启缓存**的卷（无 extra.cache，不装饰）+ 可缓存卷 ⇒ 仍应启动核对。
//
// 注：私密卷只要声明了 extra.cache 就会被装饰（Important-2：密文前缀请求期判定），因此
// 这里用「未声明缓存」的卷表达「声明了但不装饰」的情形。
func TestWiring_VerifyUsesDecoratedSet(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *Config) {
		cfg.Volumes = append(cfg.Volumes,
			VolumeConfig{Name: "ext1", Type: "webdav", DirectLink: true, Extra: cacheWiringExtra(true)},
			// 同池声明但未开缓存（无 extra.cache）⇒ 不装饰。
			VolumeConfig{Name: "nocache1", Type: "webdav"},
		)
	})
	raw := &extFS{files: map[string]string{}}
	if _, ok := w.decorate("ext1", raw).(*cache.CachedFS); !ok {
		t.Fatal("ext1 应被装饰")
	}
	other := &extFS{files: map[string]string{}}
	if got := w.decorate("nocache1", other); got != other {
		t.Fatalf("未声明 extra.cache 的卷不应被装饰（got %T）", got)
	}
	views := &stubVerifyViews{view: &extFS{files: map[string]string{}}}
	w.startVerify(views)
	w.mu.Lock()
	_, started := w.verifyPools[cacheWiringTestPool]
	w.mu.Unlock()
	if !started {
		t.Fatal("同池存在未装饰私密卷时，唯一实际被装饰卷仍应启动核对")
	}
}

// TestWiring_VerifyUserPoolStartsOnDecorate 用户卷专用池（declared==0）在卷被装饰后
// 经 tryStartVerifyVolume 启动核对（重启恢复/运行期新建路径）。
func TestWiring_VerifyUserPoolStartsOnDecorate(t *testing.T) {
	t.Parallel()
	store := NewUserVolumeStore(t.TempDir())
	if err := store.Create("alice", UserVolume{
		Name: "uv-verify", Owner: "alice", Type: "webdav", Extra: cacheWiringExtra(true),
	}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	w := newCacheWiringFixture(t, nil) // 声明集合为空（只有本地卷，不计入池）
	w.bindUserVolumeStore(store)
	views := &stubVerifyViews{view: &extFS{files: map[string]string{}}}
	w.startVerify(views) // 绑定视图（此刻无装饰卷）
	raw := &extFS{files: map[string]string{}}
	if _, ok := w.decorate("uv-verify", raw).(*cache.CachedFS); !ok {
		t.Fatal("用户卷应被装饰")
	}
	w.mu.Lock()
	_, started := w.verifyPools[cacheWiringTestPool]
	w.mu.Unlock()
	if !started {
		t.Fatal("用户卷专用池应在卷被装饰后启动核对（unverified 才能收敛）")
	}
}

// TestWiring_SecondVolumeSamePoolSkipped 用户卷专用池（declared==0）里第二个卷被运行期
// 止血守卫跳过：返回 raw 且只 Warn 一次（物理名不含卷名，一池多卷会串卷）。
func TestWiring_SecondVolumeSamePoolSkipped(t *testing.T) {
	t.Parallel()
	store := NewUserVolumeStore(t.TempDir())
	for _, name := range []string{"uv-a", "uv-b"} {
		if err := store.Create("alice", UserVolume{
			Name: name, Owner: "alice", Type: "webdav", Extra: cacheWiringExtra(true),
		}); err != nil {
			t.Fatalf("Create %s: %v", name, err)
		}
	}
	var buf bytes.Buffer
	root := t.TempDir()
	cfg := Default()
	cfg.StorageRoot = root
	cfg.Volumes = []VolumeConfig{{Name: "main", Root: root}}
	cfg.CachePools = []config.CachePoolConfig{{
		Name:     cacheWiringTestPool,
		Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}},
	}}
	w, err := buildCachePools(t.Context(), cfg, cfg.StorageRoot,
		slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	if err != nil {
		t.Fatalf("buildCachePools: %v", err)
	}
	t.Cleanup(func() { _ = w.Close() })
	w.bindUserVolumeStore(store)
	w.startVerify(&stubVerifyViews{view: &extFS{files: map[string]string{}}})

	if _, ok := w.decorate("uv-a", &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
		t.Fatal("uv-a 应被装饰")
	}
	rawB := &extFS{files: map[string]string{}}
	if got := w.decorate("uv-b", rawB); got != rawB {
		t.Fatalf("同池第二个卷应被跳过（返回 raw），got %T", got)
	}
	// 重复装饰（幂等重试）也只 Warn 一次。
	_ = w.decorate("uv-b", rawB)
	if n := strings.Count(buf.String(), "暂不支持一池多卷"); n != 1 {
		t.Fatalf("跳过告警应只出现一次，got %d：%s", n, buf.String())
	}
	// 同卷重复装饰不被自己挡住（幂等）。
	rawA := &extFS{files: map[string]string{}}
	if _, ok := w.decorate("uv-a", rawA).(*cache.CachedFS); !ok {
		t.Fatal("同卷重复装饰不得被自己的占用挡住")
	}
}

// TestWiring_VerifyKeepsRunningWhenSecondVolumeJoins 第二个不同池的卷加入后各池核对独立
// 运行并登记各自的卷（StatFunc 按 ref.Volume 路由，不再有「B 的 rel 打到 A 后端」的误删
// 风险）。
//
// 多卷共池已被运行期止血守卫拒绝，故用两个池各一个卷表达「多卷并存」。
func TestWiring_VerifyKeepsRunningWhenSecondVolumeJoins(t *testing.T) {
	t.Parallel()
	const pool2 = "pool2"
	store := NewUserVolumeStore(t.TempDir())
	extras := map[string]map[string]any{
		"uv-a": {"cache": map[string]any{"enabled": true, "pool": cacheWiringTestPool, "persist_private": true}},
		"uv-b": {"cache": map[string]any{"enabled": true, "pool": pool2, "persist_private": true}},
	}
	for _, name := range []string{"uv-a", "uv-b"} {
		if err := store.Create("alice", UserVolume{
			Name: name, Owner: "alice", Type: "webdav", Extra: extras[name],
		}); err != nil {
			t.Fatalf("Create %s: %v", name, err)
		}
	}
	w := newCacheWiringFixture(t, func(cfg *Config) {
		cfg.CachePools = append(cfg.CachePools, config.CachePoolConfig{
			Name:     pool2,
			Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}},
		})
	})
	w.bindUserVolumeStore(store)
	views := &stubVerifyViews{byVolume: map[string]*extFS{
		"uv-a": {files: map[string]string{}},
		"uv-b": {files: map[string]string{}},
	}}
	w.startVerify(views) // 绑定视图（此刻无装饰卷）

	raw := &extFS{files: map[string]string{}}
	if _, ok := w.decorate("uv-a", raw).(*cache.CachedFS); !ok {
		t.Fatal("uv-a 应被装饰")
	}
	if bound, running, _ := w.verifyBinding(cacheWiringTestPool); !running || bound != "uv-a" {
		t.Fatalf("前置：worker 应绑定 uv-a（bound=%q running=%v）", bound, running)
	}

	// 第二个卷（另一池）晚加入 ⇒ 各自核对保持运行并登记。
	if _, ok := w.decorate("uv-b", &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
		t.Fatal("uv-b 应被装饰")
	}
	if bound, running, _ := w.verifyBinding(pool2); !running || bound != "uv-b" {
		t.Fatalf("第二池的核对应启动并登记 uv-b（bound=%q running=%v）", bound, running)
	}
	if bound, running, _ := w.verifyBinding(cacheWiringTestPool); !running || bound != "uv-a" {
		t.Fatalf("首池核对应保持运行（bound=%q running=%v）", bound, running)
	}
	for _, pool := range []string{cacheWiringTestPool, pool2} {
		if p := w.pool(pool); p == nil || !p.VerifyRunning() {
			t.Fatalf("池 %q 的 worker 必须仍在运行", pool)
		}
	}
}

// TestWiring_VerifyReevaluatesAfterForgetVolume 卷删除（含同名重建）后必须按池重估：
// 0 卷停、1 卷按当前 FS 视图（重新）绑定启动、>1 停。
func TestWiring_VerifyReevaluatesAfterForgetVolume(t *testing.T) {
	t.Parallel()
	store := NewUserVolumeStore(t.TempDir())
	for _, name := range []string{"uv-a", "uv-b"} {
		if err := store.Create("alice", UserVolume{
			Name: name, Owner: "alice", Type: "webdav", Extra: cacheWiringExtra(true),
		}); err != nil {
			t.Fatalf("Create %s: %v", name, err)
		}
	}
	w := newCacheWiringFixture(t, nil)
	w.bindUserVolumeStore(store)
	views := &stubVerifyViews{byVolume: map[string]*extFS{
		"uv-a": {files: map[string]string{}},
		"uv-b": {files: map[string]string{}},
	}}
	w.startVerify(views)

	if _, ok := w.decorate("uv-a", &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
		t.Fatal("uv-a 应被装饰")
	}
	if _, running, _ := w.verifyBinding(cacheWiringTestPool); !running {
		t.Fatal("前置：单卷应已启动 worker")
	}

	// ① 删除唯一装饰卷 ⇒ 0 卷，worker 停止。
	w.forgetVolume("uv-a")
	if _, running, _ := w.verifyBinding(cacheWiringTestPool); running {
		t.Fatal("0 个装饰卷时核对登记必须注销")
	}
	if pool := w.pool(cacheWiringTestPool); pool == nil || pool.VerifyRunning() {
		t.Fatal("0 个装饰卷时 worker 必须真正退出")
	}

	// ② 同名重建 ⇒ 1 卷，按新视图重新绑定启动。
	if _, ok := w.decorate("uv-a", &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
		t.Fatal("重建 uv-a 应被装饰")
	}
	if bound, running, _ := w.verifyBinding(cacheWiringTestPool); !running || bound != "uv-a" {
		t.Fatalf("重建后应重新启动并绑定 uv-a（bound=%q running=%v）", bound, running)
	}
	if pool := w.pool(cacheWiringTestPool); pool == nil || !pool.VerifyRunning() {
		t.Fatal("重建后 worker 必须真正运行")
	}

	// ③ 卷删除后同池名额释放 ⇒ 另一个卷可以装饰并接管核对（守卫不残留）。
	w.forgetVolume("uv-a")
	if _, running, _ := w.verifyBinding(cacheWiringTestPool); running {
		t.Fatal("卷删除后核对登记必须注销")
	}
	if _, ok := w.decorate("uv-b", &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
		t.Fatal("池名额释放后 uv-b 应可被装饰")
	}
	if bound, running, _ := w.verifyBinding(cacheWiringTestPool); !running || bound != "uv-b" {
		t.Fatalf("uv-b 接管后核对应重新启动并绑定它（bound=%q running=%v）", bound, running)
	}
	if pool := w.pool(cacheWiringTestPool); pool == nil || !pool.VerifyRunning() {
		t.Fatal("uv-b 接管后 worker 必须仍在运行")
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
	w := newCacheWiringFixture(t, func(c *Config) { c.StorageRoot = cfg.StorageRoot })
	h.cacheWiring = w
	h.SetUserVolumeStore(NewUserVolumeStore(cfg.StorageRoot))
	t.Cleanup(func() {
		capacity.SetFSDecorator(nil)
		_ = w.Close()
	})
	w.install() // 建卷链路经 capacity.WrapStorageVolume 才会真正装饰
	// 用户卷专用池（声明集合为空）：装饰后即应启动核对。
	w.startVerify(&stubVerifyViews{view: &extFS{files: map[string]string{}}})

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
	pool := w.pool(cacheWiringTestPool)
	if pool == nil || !pool.VerifyRunning() {
		t.Fatal("前置：建卷后核对 worker 应已启动")
	}
	before := w.cachedFS("uvdup")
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
	if got := w.cachedFS("uvdup"); got != before {
		t.Fatal("重名建卷失败不得替换既有卷的缓存装饰器（liveCFS）")
	}
	if _, ok := w.volumeInfo("uvdup"); !ok {
		t.Fatal("重名建卷失败不得清掉既有卷的缓存事实")
	}
}

// TestWiring_MultiVolumeGuardIsAtomicUnderConcurrency 并发装饰同池多卷时，守卫的
// 「检查池是否被占用 → 登记」必须原子：最终**恰好一个**卷被装饰，其余返回 raw。
//
// 这是对 decorateMu 的**结构**锁定：去掉锁后并发装饰会都看到空集合而全部通过
// （TOCTOU 的确定性复现依赖调度，故本用例只作为回归护栏）。
func TestWiring_MultiVolumeGuardIsAtomicUnderConcurrency(t *testing.T) {
	t.Parallel()
	store := NewUserVolumeStore(t.TempDir())
	names := []string{"uv-1", "uv-2", "uv-3", "uv-4"}
	for _, name := range names {
		if err := store.Create("alice", UserVolume{
			Name: name, Owner: "alice", Type: "webdav", Extra: cacheWiringExtra(true),
		}); err != nil {
			t.Fatalf("Create %s: %v", name, err)
		}
	}
	w := newCacheWiringFixture(t, nil)
	w.bindUserVolumeStore(store)
	views := &stubVerifyViews{byVolume: map[string]*extFS{}}
	for _, name := range names {
		views.byVolume[name] = &extFS{files: map[string]string{}}
	}
	w.startVerify(views)

	var wg sync.WaitGroup
	for _, name := range names {
		wg.Add(1)
		go func(n string) {
			defer wg.Done()
			_, _ = w.decorate(n, &extFS{files: map[string]string{}}).(*cache.CachedFS)
		}(name)
	}
	wg.Wait()

	pool := w.pool(cacheWiringTestPool)
	if pool == nil {
		t.Fatal("池未打开")
	}
	decorated := w.decoratedVolumesForPool(cacheWiringTestPool)
	if len(decorated) != 1 {
		t.Fatalf("同池并发装饰最终应恰好一个卷被装饰，got %v", decorated)
	}
	if bound, running, _ := w.verifyBinding(cacheWiringTestPool); !running || bound != decorated[0] {
		t.Fatalf("核对登记必须与唯一被装饰卷一致（bound=%q running=%v decorated=%v）", bound, running, decorated)
	}
	if !pool.VerifyRunning() {
		t.Fatal("唯一被装饰卷的核对 worker 必须运行")
	}
}

// TestWiring_VerifyReconcileConvergesUnderConcurrency 并发驱动同一池的核对重估：装饰期守卫使
// 「同池多卷」在正常流程不可达（第二个卷返回 raw），本用例直接注入 liveCFS 模拟历史态/
// 直接装配。
//
// 本用例只作**最终态自洽的回归护栏**（worker 运行且绑定完整卷集合）：注入后卷集合稳定、
// `StartVerify` 幂等且 `registerVerifyPool` 由 `w.mu` 串行，去掉 `verifyPoolLock` 后
// 本用例在多数调度下仍会通过 ⇒ **不覆盖该锁的必要性**（该锁防的是「快照后卷集合变化」的
// 交错，确定性复现需在临界区内注入变更，当前未做）。
func TestWiring_VerifyReconcileConvergesUnderConcurrency(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *Config) {
		cfg.Volumes = append(cfg.Volumes,
			VolumeConfig{Name: "v1", Type: "webdav", DirectLink: true, Extra: cacheWiringExtra(true)},
			VolumeConfig{Name: "v2", Type: "webdav", DirectLink: true, Extra: cacheWiringExtra(true)},
		)
	})
	pool := w.pool(cacheWiringTestPool)
	if pool == nil {
		t.Fatal("池未打开")
	}
	views := &stubVerifyViews{view: &extFS{files: map[string]string{}}}
	w.startVerify(views)
	// 绕过装饰守卫，直接注入两个已装饰卷（正常装配流程不会产生该状态）。
	for _, name := range []string{"v1", "v2"} {
		cfs, err := cache.NewCachedFS(&extFS{files: map[string]string{}}, pool, cache.FSOptions{
			Volume: name,
			Policy: mustCachePolicy(t, w, name),
			Entry:  cache.EntryContext{Private: true},
		})
		if err != nil {
			t.Fatalf("NewCachedFS(%s): %v", name, err)
		}
		w.rememberCachedFS(name, cfs)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			w.reconcileVerifyPool(cacheWiringTestPool, views)
		})
	}
	wg.Wait()
	if got := w.decoratedVolumesForPool(cacheWiringTestPool); len(got) != 2 {
		t.Fatalf("注入的两个卷都应被枚举，got %v", got)
	}
	if bound, running, _ := w.verifyBinding(cacheWiringTestPool); !running || bound != "v1,v2" {
		t.Fatalf("并发重估最终态应登记完整卷集合（bound=%q running=%v）", bound, running)
	}
	if !pool.VerifyRunning() {
		t.Fatal("并发重估最终态 worker 必须运行")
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
	store := NewUserVolumeStore(cfg.StorageRoot)
	w := newCacheWiringFixture(t, func(c *Config) { c.StorageRoot = cfg.StorageRoot })
	h.cacheWiring = w
	h.SetUserVolumeStore(store)
	t.Cleanup(func() {
		capacity.SetFSDecorator(nil)
		_ = w.Close()
	})
	w.install()
	w.startVerify(&stubVerifyViews{view: &extFS{files: map[string]string{}}})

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
	pool := w.pool(cacheWiringTestPool)
	if pool == nil || !pool.VerifyRunning() {
		t.Fatal("前置：uv-ok 的核对 worker 应已启动")
	}

	// 注入「非重名」存储失败（MkdirAll/Marshal 失败的等价替身）。
	store.createFailHook = func(_, name string) error {
		if name == "uv-bad" {
			return errors.New("注入的存储写入失败")
		}
		return nil
	}
	if rec := post("uv-bad"); rec.Code != http.StatusConflict {
		t.Fatalf("注错建卷 = %d body=%s", rec.Code, rec.Body.String())
	}
	if _, ok := w.volumeInfo("uv-bad"); ok {
		t.Fatal("非重名失败必须撤销幻影卷事实（否则同池多算一卷）")
	}
	if w.cachedFS("uv-bad") != nil {
		t.Fatal("非重名失败必须撤销幻影装饰器（liveCFS）")
	}
	if !pool.VerifyRunning() {
		t.Fatal("非重名失败回滚后，合法卷 uv-ok 的核对 worker 必须仍在运行")
	}
}

// TestUserVolumeCreate_CrossOwnerSameNameKeepsExisting 跨 owner 同名卷：B 已登记且核对
// 在跑，A 的同名建卷请求必须 409 且不得动 B 的事实/装饰器/worker（安全审查 HIGH：
// 缓存登记是全局 name 维度，store 是 (owner,name) 维度）。
func TestUserVolumeCreate_CrossOwnerSameNameKeepsExisting(t *testing.T) {
	// sproxy:serial: 走真实装配（install 进程级 FS 装饰器）+ 建卷 handler，无法并行。
	registerUserVolTestBackend()
	cfg := Default()
	cfg.StorageRoot = t.TempDir()
	cfg.Volumes = []VolumeConfig{{Name: "main", Root: cfg.StorageRoot}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("cfg.Validate: %v", err)
	}
	h := buildVolSetHandlers(t, cfg)
	w := newCacheWiringFixture(t, func(c *Config) { c.StorageRoot = cfg.StorageRoot })
	h.cacheWiring = w
	h.SetUserVolumeStore(NewUserVolumeStore(cfg.StorageRoot))
	t.Cleanup(func() {
		capacity.SetFSDecorator(nil)
		_ = w.Close()
	})
	w.install()
	w.startVerify(&stubVerifyViews{view: &extFS{files: map[string]string{}}})

	create := func(actor, name string) *httptest.ResponseRecorder {
		mux := userVolWrap(h, actor)
		body := `{"name":"` + name + `","type":"` + userVolumeTestType + `","extra":{"cache":{"pool":"` +
			cacheWiringTestPool + `","persist_private":true}}}`
		req := httptest.NewRequest(http.MethodPost, "/api/volumes/user", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	if rec := create("bob", "shared-vol"); rec.Code != http.StatusOK {
		t.Fatalf("bob 建卷 = %d body=%s", rec.Code, rec.Body.String())
	}
	before := w.cachedFS("shared-vol")
	pool := w.pool(cacheWiringTestPool)
	if before == nil || pool == nil || !pool.VerifyRunning() {
		t.Fatal("前置：B 的装饰器与核对 worker 应就绪")
	}

	if rec := create("alice", "shared-vol"); rec.Code != http.StatusConflict {
		t.Fatalf("alice 同名建卷 = %d, want 409 body=%s", rec.Code, rec.Body.String())
	}
	if got := w.cachedFS("shared-vol"); got != before {
		t.Fatal("跨 owner 同名失败不得替换 B 的缓存装饰器")
	}
	if _, ok := w.volumeInfo("shared-vol"); !ok {
		t.Fatal("跨 owner 同名失败不得清除 B 的缓存事实")
	}
	if !pool.VerifyRunning() {
		t.Fatal("跨 owner 同名失败不得停掉 B 的核对 worker")
	}
	if bound, running, _ := w.verifyBinding(cacheWiringTestPool); !running || bound != "shared-vol" {
		t.Fatalf("B 的 worker 绑定应保持（bound=%q running=%v）", bound, running)
	}
}

// TestWiring_SnapshotRestoreKeepsExistingVolume 直接锁定快照/恢复机制：失败尝试覆盖
// 卷事实/装饰器后，按快照恢复必须还原既有卷（extra/装饰器/核对绑定）。
func TestWiring_SnapshotRestoreKeepsExistingVolume(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, nil)
	views := &stubVerifyViews{view: &extFS{files: map[string]string{}}}
	w.startVerify(views)

	w.noteVolume("bob", volume.Volume{Name: "shared", Type: "webdav", DirectLink: true, Extra: cacheWiringExtra(true)})
	before := w.decorate("shared", &extFS{files: map[string]string{}}).(*cache.CachedFS)
	if before == nil {
		t.Fatal("前置：既有卷应被装饰")
	}
	pool := w.pool(cacheWiringTestPool)
	if pool == nil || !pool.VerifyRunning() {
		t.Fatal("前置：既有卷核对 worker 应运行")
	}
	snap := w.snapshotVolume("shared")
	if snap == nil {
		t.Fatal("既有登记应产生非空快照")
	}

	// 模拟失败尝试：覆盖卷事实并换一个装饰器实例（liveCFS 被替换）。
	w.noteVolume("alice", volume.Volume{Name: "shared", Type: "webdav", DirectLink: true, Extra: cacheWiringExtra(false)})
	if got := w.decorate("shared", &extFS{files: map[string]string{}}); got == syncpkg.FS(before) {
		t.Fatal("前置：失败尝试应替换装饰器实例")
	}

	// 回滚：恢复既有事实/装饰器，并保留 worker。
	w.restoreVolume("shared", snap)
	if got := w.cachedFS("shared"); got != before {
		t.Fatal("恢复后装饰器必须是既有实例")
	}
	info, ok := w.volumeInfo("shared")
	if !ok {
		t.Fatal("恢复后既有卷事实必须存在")
	}
	ex, configured, err := volumeCacheExtra("shared", info.extra)
	if err != nil || !configured || !ex.PersistPrivate {
		t.Fatalf("恢复后应为既有卷的 extra（persist_private=true），got %+v err=%v", ex, err)
	}
	if !pool.VerifyRunning() {
		t.Fatal("恢复后既有卷的核对 worker 必须仍在运行")
	}
	if bound, running, _ := w.verifyBinding(cacheWiringTestPool); !running || bound != "shared" {
		t.Fatalf("恢复后 worker 绑定应保持（bound=%q running=%v）", bound, running)
	}
}

// TestUserVolumeCreate_CrossOwnerFailureRestoresExistingFacts 失败尝试确实进入装饰后
// 才失败（并发窗口的等价构造）：既有 B 卷缓存登记必须按快照原样恢复，不得被 A 的失败
// 尝试清掉（全局 name 维度 vs store (owner,name) 维度的键空间修复）。
func TestUserVolumeCreate_CrossOwnerFailureRestoresExistingFacts(t *testing.T) {
	// sproxy:serial: 走真实装配（install 进程级 FS 装饰器）+ 建卷 handler，无法并行。
	registerUserVolTestBackend()
	cfg := Default()
	cfg.StorageRoot = t.TempDir()
	cfg.Volumes = []VolumeConfig{{Name: "main", Root: cfg.StorageRoot}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("cfg.Validate: %v", err)
	}
	h := buildVolSetHandlers(t, cfg)
	store := NewUserVolumeStore(cfg.StorageRoot)
	w := newCacheWiringFixture(t, func(c *Config) { c.StorageRoot = cfg.StorageRoot })
	h.cacheWiring = w
	h.SetUserVolumeStore(store)
	t.Cleanup(func() {
		capacity.SetFSDecorator(nil)
		_ = w.Close()
	})
	w.install()
	w.startVerify(&stubVerifyViews{view: &extFS{files: map[string]string{}}})

	// B 的缓存登记（不落 store/卷集，等价于并发窗口里「登记已完成、注册尚未完成」）。
	w.noteVolume("bob", volume.Volume{Name: "shared", Type: "webdav", DirectLink: true, Extra: cacheWiringExtra(true)})
	before := w.decorate("shared", &extFS{files: map[string]string{}}).(*cache.CachedFS)
	pool := w.pool(cacheWiringTestPool)
	if before == nil || pool == nil || !pool.VerifyRunning() {
		t.Fatal("前置：B 的装饰器与核对应就绪")
	}

	// A 的同名建卷进入装饰后才失败（存储注入失败）。
	store.createFailHook = func(_, name string) error {
		if name == "shared" {
			return errors.New("注入的存储写入失败")
		}
		return nil
	}
	mux := userVolWrap(h, "alice")
	body := `{"name":"shared","type":"` + userVolumeTestType + `","extra":{"cache":{"pool":"` +
		cacheWiringTestPool + `","persist_private":true}}}`
	req := httptest.NewRequest(http.MethodPost, "/api/volumes/user", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("A 同名建卷 = %d body=%s", rec.Code, rec.Body.String())
	}
	if got := w.cachedFS("shared"); got != before {
		t.Fatal("失败尝试后必须恢复 B 的装饰器实例")
	}
	info, ok := w.volumeInfo("shared")
	if !ok {
		t.Fatal("失败尝试后必须恢复 B 的卷事实")
	}
	ex, configured, err := volumeCacheExtra("shared", info.extra)
	if err != nil || !configured || !ex.PersistPrivate {
		t.Fatalf("恢复的应为 B 的 extra（persist_private=true），got %+v", ex)
	}
	if !pool.VerifyRunning() {
		t.Fatal("失败尝试后 B 的核对 worker 必须仍在运行")
	}
	if bound, running, _ := w.verifyBinding(cacheWiringTestPool); !running || bound != "shared" {
		t.Fatalf("恢复后 worker 绑定应保持（bound=%q running=%v）", bound, running)
	}
}

// TestCacheVerifyStat_NoStableMTime 核对回调：mtime 恒 0、不存在 ⇒ fs.ErrNotExist。
func TestCacheVerifyStat_NoStableMTime(t *testing.T) {
	t.Parallel()
	views := &stubVerifyViews{view: &extFS{files: map[string]string{"alice/user/a.bin": "hello"}}}
	stat := cacheVerifyStat(views)
	ref := cache.EntryRef{Owner: "alice", Volume: "ext", Path: "alice/user/a.bin"}
	size, mtime, err := stat(t.Context(), ref)
	if err != nil || size != 5 || mtime != 0 {
		t.Fatalf("命中 = (%d,%d,%v), want (5,0,nil)", size, mtime, err)
	}
	missing := cache.EntryRef{Owner: "alice", Volume: "ext", Path: "alice/user/none.bin"}
	if _, _, err := stat(t.Context(), missing); err == nil {
		t.Fatal("远端不存在必须返回错误（fs.ErrNotExist）")
	}
}

// innerStatFS 包装一个 FS，自身 Stat 返回与被包装内层**不同**的合成值。
//
// 用途：锁定核对 Stat 必须下探 `sync.Innermost`——`CachedFS.Stat` 对 `local_only` 会
// 合成元信息，直接 `view.Stat` 在「核候选排除 local_only」之外没有结构性保证；未来
// 语义扩展时会把合成值当远端事实并误删缓存。
type innerStatFS struct {
	syncpkg.FS
	inner syncpkg.FS
}

func (f *innerStatFS) Inner() syncpkg.FS { return f.inner }

// stubInnerStatViews 返回 innerStatFS 视图（stubVerifyViews 的字段类型固定为 *extFS，
// 本用例需要另一种 FS 实现）。
type stubInnerStatViews struct{ view *innerStatFS }

func (s *stubInnerStatViews) VolumeView(string, registry.ViewUse) (syncpkg.FS, bool) {
	if s.view == nil {
		return nil, false
	}
	return s.view, true
}

// TestCacheVerifyStat_BypassesDecorators 核对 Stat 取最内层原始远端，不读装饰器合成值。
func TestCacheVerifyStat_BypassesDecorators(t *testing.T) {
	t.Parallel()
	remote := &extFS{files: map[string]string{"alice/user/a.bin": "hello"}}
	synthetic := &extFS{files: map[string]string{"alice/user/a.bin": "a synthetic size from the decorator"}}
	views := &stubInnerStatViews{view: &innerStatFS{FS: synthetic, inner: remote}}
	ref := cache.EntryRef{Owner: "alice", Volume: "ext", Path: "alice/user/a.bin"}
	size, mtime, err := cacheVerifyStat(views)(t.Context(), ref)
	if err != nil || size != 5 || mtime != 0 {
		t.Fatalf("核对 Stat 必须下探最内层远端：got (%d,%d,%v), want (5,0,nil)", size, mtime, err)
	}
}

// TestSetAvailable_UpdatesSelector 动态盘探测回填选盘器；探测失败保持未知。
func TestSetAvailable_UpdatesSelector(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *Config) {
		// 动态盘：max_bytes<=0（按物理可用量）。
		cfg.CachePools[0].Storages[0].MaxBytes = 0
	})
	pool := w.pool(cacheWiringTestPool)
	if pool == nil {
		t.Fatal("池未打开")
	}
	// 前置：容量未知 ⇒ 选盘器不做空间预检（大额预留也「可选」）。
	if err := pool.Reserve(2 << 20); err != nil {
		t.Fatalf("未知容量盘不做预检，got %v", err)
	}
	// 探测成功（1 MiB）⇒ 大额预留必须被拒（证明 SetAvailable 真的回填了选盘器）。
	w.probeFn = func(context.Context, string) (int64, error) { return 1 << 20, nil }
	w.probeDynamicOnce(t.Context())
	if err := pool.Reserve(2 << 20); err == nil {
		t.Fatal("已知仅 1 MiB 时 2 MiB 预留应失败（探测未回填选盘器）")
	}
	// 探测失败 ⇒ 回到未知（不是「已满」）：不做预检，大额预留重新可选。
	w.probeFn = func(context.Context, string) (int64, error) { return 0, errProbeFailed }
	w.probeDynamicOnce(t.Context())
	if err := pool.Reserve(2 << 20); err != nil {
		t.Fatalf("探测失败应保持未知（不得误判已满），got %v", err)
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
	w.bindSettingsStore(registry.NewStateSettingsStore(localStateStoreForTest(t)))
	rr := doSettingsReq(t, settingsRoutes(h), settingsCtx("boss", string(accesskey.RoleAdmin)),
		http.MethodGet, "/api/volumes/priv/settings", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET = %d body=%s", rr.Code, rr.Body.String())
	}
	view := findCacheSection(t, rr.Body.Bytes())
	if !view.Enabled || view.Baseline.PersistPrivate {
		t.Fatalf("私密卷基线回显不符: %+v", view)
	}
	policy, err := w.policyFor(cacheWiringTestPool, "priv", false, w.cipherPrefixesProvider("priv"))
	if err != nil {
		t.Fatalf("policyFor: %v", err)
	}
	if d := policy.Decide("alice/user/plain.bin", 10, cache.EntryContext{Private: true}); d.Action != cache.ActionNoCache {
		t.Errorf("未 persist_private 的私密卷不得缓存明文，got %v", d.Action)
	}
}

// TestDynamicProbeTargets_OnlyDynamicDisks 探测目标 = 仅动态盘（max_bytes<=0），
// 索引与池内 `Storage.Index` 同源（位置序）。
func TestDynamicProbeTargets_OnlyDynamicDisks(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *Config) {
		cfg.CachePools[0].Storages = []config.CacheStorageConfig{
			{Path: t.TempDir(), MaxBytes: 1 << 20},
			{Path: t.TempDir(), MaxBytes: 0},
		}
	})
	if len(w.probeTargets) != 1 {
		t.Fatalf("探测目标 = %+v, want 仅动态盘 1 块", w.probeTargets)
	}
	if w.probeTargets[0].index != 1 {
		t.Fatalf("动态盘索引 = %d, want 1（与 Storage.Index 同源）", w.probeTargets[0].index)
	}
}

// ---- 测试辅助 ----

// findCacheSection 从 settings 回包中取出 cache 分区并解析为回显视图。
func findCacheSection(t *testing.T, body []byte) cacheSettingsView {
	t.Helper()
	var got struct {
		Settings []registry.VolumeSettings `json:"settings"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("解析 settings 回包: %v body=%s", err, body)
	}
	for _, s := range got.Settings {
		if s.Key != cacheSettingsSection {
			continue
		}
		var v cacheSettingsView
		if err := json.Unmarshal(s.Value, &v); err != nil {
			t.Fatalf("解析 cache 分区: %v value=%s", err, s.Value)
		}
		return v
	}
	t.Fatalf("回包中没有 cache 分区: %s", body)
	return cacheSettingsView{}
}

// conflictSettingsStore 每次 Save 都返回版本冲突（覆盖 409 映射）。
type conflictSettingsStore struct{}

func (conflictSettingsStore) Load(context.Context, string) (json.RawMessage, int64, error) {
	return nil, 0, nil
}
func (conflictSettingsStore) Save(context.Context, string, json.RawMessage, int64) (int64, error) {
	return 0, registry.ErrSettingsVersionConflict
}
func (conflictSettingsStore) Delete(context.Context, string) error { return nil }

// stubVerifyViews 是 cacheVerifyViews 的替身（固定返回同一卷视图）。
type stubVerifyViews struct {
	view     *extFS
	byVolume map[string]*extFS
}

func (s *stubVerifyViews) VolumeView(name string, _ registry.ViewUse) (syncpkg.FS, bool) {
	if fs := s.byVolume[name]; fs != nil {
		return fs, true
	}
	if s.view == nil {
		return nil, false
	}
	return s.view, true
}

// 编译期断言：wiring 的后台接线不依赖 *registry.Set 具体类型（窄接口即可测试）。
var _ cacheVerifyViews = (*stubVerifyViews)(nil)

// errProbeFailed 是动态盘探测失败的注入错误。
var errProbeFailed = errors.New("探测失败")

// storeCacheLocalOnly 在给定池里落一条 local_only 条目（构造「待补传的唯一本地副本」）。
func storeCacheLocalOnly(t *testing.T, pool *cache.Pool, ref cache.EntryRef, data []byte) {
	t.Helper()
	storeCacheEntry(t, pool, ref, data, cache.StateLocalOnly)
}

// storeCacheEntry 在给定池里按任意身份落一条指定状态的条目（构造窗口部分条目等前置状态）。
func storeCacheEntry(t *testing.T, pool *cache.Pool, ref cache.EntryRef, data []byte, state cache.State) {
	t.Helper()
	h, err := pool.BeginWrite(ref, int64(len(data)))
	if err != nil {
		t.Fatalf("BeginWrite: %v", err)
	}
	if _, werr := h.Write(data); werr != nil {
		t.Fatalf("Write: %v", werr)
	}
	if cerr := h.Commit(int64(len(data)), state); cerr != nil {
		t.Fatalf("Commit: %v", cerr)
	}
}

// TestExternalDelete_PurgesLocalOnlyCache 锁定任务 13 第 2 轮 I2：**用户显式删除**（外部卷硬删
// 接缝）成功后必须对同一坐标 force purge——否则 `local_only` 仍被 Stat 合成/OpenRead 命中
// （用户以为删了却仍可读），补传还会把已删除对象回写（删除后复活）。
//
// 对照（同一接缝）：远端删除**失败**时不得清本地副本（唯一副本不能丢）。
// 「调用方写失败自清」走的是裸 FS `Delete`（pkg/transfer / pkg/cloud），不经本接缝——
// 其保留 local_only 的语义由 cache 包 `TestDelete_KeepsLocalOnly` 锁定。
func TestExternalDelete_PurgesLocalOnlyCache(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// ① 用户删除成功 ⇒ local_only 清除。
	fs := newOpsFS()
	h, _ := newOpsEnv(t, fs)
	w, _ := newCacheOpsFixture(t, nil)
	h.cacheWiring = w
	pool := w.pool(cacheWiringTestPool)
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
	storeCacheLocalOnly(t, pool, ref, []byte("hello"))
	storeCacheEntry(t, pool, sibling, []byte("sib"), cache.StateClean)

	ops := externalVolumeOps{h: h}
	if ok, err := ops.ExternalDelete(ctx, "alice", "ext", "f.bin", ""); !ok || err != nil {
		t.Fatalf("ExternalDelete=(%v,%v)", ok, err)
	}
	if fs.has(key) {
		t.Fatal("远端对象应已删除")
	}
	if _, ok := pool.Lookup(ref); ok {
		t.Fatal("用户显式删除成功后必须清除 local_only（否则可读并会被补传复活）")
	}
	if _, ok := pool.Lookup(sibling); !ok {
		t.Fatal("对象精确失效不得误伤同前缀的其它对象（f.bin/child）")
	}
	// 「不可再读」：删除后既不得合成存在性，也不得再从缓存打开该路径。
	cfs := w.cachedFS("ext")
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

	// ② 远端删除失败 ⇒ 保留 local_only。
	fs2 := newOpsFS()
	h2, _ := newOpsEnv(t, fs2)
	w2, _ := newCacheOpsFixture(t, nil)
	h2.cacheWiring = w2
	pool2 := w2.pool(cacheWiringTestPool)
	if pool2 == nil {
		t.Fatal("缓存池未打开")
	}
	const key2 = "alice/user/g.bin"
	fs2.put(key2, "hello")
	fs2.deleteErr[key2] = errors.New("远端 IO 失败")
	ref2 := cache.EntryRef{Owner: "alice", Volume: "ext", Path: key2}
	storeCacheLocalOnly(t, pool2, ref2, []byte("hello"))

	if ok, err := (externalVolumeOps{h: h2}).ExternalDelete(ctx, "alice", "ext", "g.bin", ""); ok || err == nil {
		t.Fatalf("远端删除失败应返回错误，got (%v,%v)", ok, err)
	}
	if _, ok := pool2.Lookup(ref2); !ok {
		t.Fatal("远端删除失败时必须保留 local_only（唯一本地副本）")
	}
}

// TestExternalRemoveDir_PurgesDirectoryCache 锁定任务 13 第 3 轮：用户显式 `rmdir force=true`
// 成功后，目录前缀下的缓存条目（含 local_only）必须强清——否则子对象仍可被 Stat/OpenRead 命中，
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
	pool := w.pool(cacheWiringTestPool)
	if pool == nil {
		t.Fatal("缓存池未打开")
	}
	inside := cache.EntryRef{Owner: "alice", Volume: "ext", Path: "alice/user/dir/a.bin"}
	outside := cache.EntryRef{Owner: "alice", Volume: "ext", Path: "alice/user/dirish.txt"}
	storeCacheLocalOnly(t, pool, inside, []byte("a"))
	storeCacheLocalOnly(t, pool, outside, []byte("z"))

	ok, err := (externalVolumeOps{h: h}).ExternalRemoveDir(ctx, "alice", "ext", "dir", true)
	if !ok || err != nil {
		t.Fatalf("ExternalRemoveDir=(%v,%v)", ok, err)
	}
	if fs.has("alice/user/dir/a.bin") {
		t.Fatal("目录及子对象应已删除")
	}
	if _, ok := pool.Lookup(inside); ok {
		t.Fatal("用户显式删目录后其下 local_only 必须清除（否则可读并会被补传复活）")
	}
	if _, ok := pool.Lookup(outside); !ok {
		t.Fatal("前缀边界（dirish.txt）不得被误伤")
	}
}

// TestWiring_DisableRecyclesResources 锁定 P3-1：装配失败路径必须走完整 Close（回收池/
// worker/文件锁），不能只摘进程级装饰器——泄漏的池句柄与 cache 盘锁会挡住下一次启动。
func TestWiring_DisableRecyclesResources(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, nil)
	if w.pool(cacheWiringTestPool) == nil {
		t.Fatal("前置：池应已打开")
	}
	w.Disable()
	if w.pool(cacheWiringTestPool) != nil {
		t.Fatal("Disable 后池应已关闭并从 wiring 摘除")
	}
	w.mu.Lock()
	closed := w.closed
	locks := len(w.locks)
	w.mu.Unlock()
	if !closed || locks != 0 {
		t.Fatalf("Disable 应完成关闭：closed=%v locks=%d", closed, locks)
	}
}

// TestWiring_CloseStopsVerifyAndClearsViews 锁定 P3-3：Close 必须走 `stopVerify` 的单一
// 实现（注销登记 + StopVerify + 清卷视图）——留着 `verifyViews` 会让关闭后的 forgetVolume
// 仍尝试重估核对接线（对已关闭池发 Stat）。
func TestWiring_CloseStopsVerifyAndClearsViews(t *testing.T) {
	t.Parallel()
	w2, _ := newCacheOpsFixture(t, nil)
	vs := registry.NewSet(
		[]volume.Volume{{Name: "main"}, {Name: "ext", Type: "webdav", DirectLink: true}},
		nil, nil, nil, "main",
	)
	t.Cleanup(func() { _ = vs.Close() })
	w2.bindVolumeSet(vs)
	w2.startVerify(&stubVerifyViews{view: &extFS{files: map[string]string{}}})
	w2.mu.Lock()
	_, started := w2.verifyPools[cacheWiringTestPool]
	w2.mu.Unlock()
	if !started {
		t.Fatal("前置：单卷池应已启动核对")
	}
	if err := w2.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	w2.mu.Lock()
	views := w2.verifyViews
	pools := len(w2.verifyPools)
	w2.mu.Unlock()
	if views != nil || pools != 0 {
		t.Fatalf("Close 必须清空核对接线：views=%v pools=%d", views != nil, pools)
	}
}
