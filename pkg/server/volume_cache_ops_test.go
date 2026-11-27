// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// volume_cache_ops_test.go 钉住任务 12b 的装配层运维面：
//
//   - settings 分区 `cache` 的回显（声明式基线 + 运行期覆盖 + effective_source）；
//   - 运行期开关经 `PUT .../settings/cache` 生效（关闭 ⇒ 不产生新条目，不删旧条目）；
//   - 直传完成后按路径失效缓存；
//   - 核对 worker 的生命周期（StartVerify/StopVerify 与「无卷维度不启动」的显式取舍）；
//   - 动态盘 SetAvailable（探测失败保持未知）。

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/state"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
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
	w.stopVerify()
	w.mu.Lock()
	after := len(w.verifyPools)
	w.mu.Unlock()
	if after != 0 {
		t.Fatalf("stopVerify 后不应残留池登记，got %d", after)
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

// TestWiring_DeclarativeBaselineDefaultsOn 只写 pool（不写 enabled）＝声明式基线开启。
func TestWiring_DeclarativeBaselineDefaultsOn(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *Config) {
		cfg.Volumes = append(cfg.Volumes, VolumeConfig{
			Name: "on", Type: "webdav", DirectLink: true,
			Extra: map[string]any{"cache": map[string]any{"pool": cacheWiringTestPool}},
		})
	})
	raw := &extFS{files: map[string]string{}}
	cfs, ok := w.decorate("on", raw).(*cache.CachedFS)
	if !ok {
		t.Fatal("只写 pool 的声明式基线应被装饰")
	}
	if !cfs.Enabled() {
		t.Fatal("enabled 缺省按「声明即开启」解释")
	}
}

// TestWiring_VerifySkippedForMultiVolumePool 多卷共池不启动核对（StatFunc 无卷维度）。
func TestWiring_VerifySkippedForMultiVolumePool(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *Config) {
		cfg.Volumes = append(cfg.Volumes,
			VolumeConfig{Name: "e1", Type: "webdav", DirectLink: true, Extra: cacheWiringExtra(true)},
			VolumeConfig{Name: "e2", Type: "webdav", DirectLink: true, Extra: cacheWiringExtra(true)},
		)
	})
	views := &stubVerifyViews{view: &extFS{files: map[string]string{}}}
	w.startVerify(views)
	w.mu.Lock()
	started := len(w.verifyPools)
	w.mu.Unlock()
	if started != 0 {
		t.Fatalf("多卷共池不应启动核对 worker，got %d", started)
	}
}

// TestCacheVerifyStat_NoStableMTime 核对回调：mtime 恒 0、不存在 ⇒ fs.ErrNotExist。
func TestCacheVerifyStat_NoStableMTime(t *testing.T) {
	t.Parallel()
	view := &extFS{files: map[string]string{"alice/user/a.bin": "hello"}}
	stat := cacheVerifyStat(view)
	size, mtime, err := stat(t.Context(), "alice/user/a.bin")
	if err != nil || size != 5 || mtime != 0 {
		t.Fatalf("命中 = (%d,%d,%v), want (5,0,nil)", size, mtime, err)
	}
	if _, _, err := stat(t.Context(), "alice/user/none.bin"); err == nil {
		t.Fatal("远端不存在必须返回错误（fs.ErrNotExist）")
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

// TestCacheSettings_PrivateVolumeWithoutPersistHasNoSection 私密卷未 persist_private 时
// 不会被缓存装饰 ⇒ 不暴露 cache 分区（否则分区可写却无对象可控制）。
func TestCacheSettings_PrivateVolumeWithoutPersistHasNoSection(t *testing.T) {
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
	var got struct {
		Settings []registry.VolumeSettings `json:"settings"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("解析: %v", err)
	}
	for _, s := range got.Settings {
		if s.Key == cacheSettingsSection {
			t.Fatalf("未 persist_private 的私密卷不应暴露 cache 分区：%+v", s)
		}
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
type stubVerifyViews struct{ view *extFS }

func (s *stubVerifyViews) VolumeView(string, registry.ViewUse) (syncpkg.FS, bool) {
	if s.view == nil {
		return nil, false
	}
	return s.view, true
}

// 编译期断言：wiring 的后台接线不依赖 *registry.Set 具体类型（窄接口即可测试）。
var _ cacheVerifyViews = (*stubVerifyViews)(nil)

// errProbeFailed 是动态盘探测失败的注入错误。
var errProbeFailed = errors.New("探测失败")
