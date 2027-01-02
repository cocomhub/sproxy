// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumecache

// settings_and_wiring_gaps_test.go 补齐 volumecache 剩余未覆盖的装配/接线面：
//   - Deps nil 安全访问器（deps_accessors.go）：nil/零值服务全部安全 + 注入后委托；
//   - EnsureCacheSettingsStore：nil/无目录不绑定、SettingsStateDir 绑定（含幂等）、
//     **空目录不得用空根构造 LocalStateStore**（回归）；
//   - CollectAllVolumeSettings：后端分区与 cache 分区合并/错误传播/无基线；
//   - SnapshotVolumeHandle / RestoreVolumeHandle 适配层（nil/未知/外类型句柄/有效句柄）；
//   - VerifyViewsSnapshot / RunCacheRecover / RunCacheRecoverOnce；
//   - StartDiskProbe 生命周期（立即一轮/幂等/Close 取消 join）与 closeResources 回收。

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/uservolume"
	"github.com/cocomhub/sproxy/pkg/state"
	"github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// TestDepsAccessors_NilSafeAndDelegates 覆盖 deps_accessors.go 的全部访问器：
// nil 服务 / 零值 Deps 不 panic 且返回降级值；注入后正确委托。
func TestDepsAccessors_NilSafeAndDelegates(t *testing.T) {
	t.Parallel()
	var nilSvc *Service
	if nilSvc.boundVolSet() != nil {
		t.Fatal("nil Service boundVolSet 应 nil")
	}
	if nilSvc.volumeAllowed("a", "v") {
		t.Fatal("nil Service volumeAllowed 应 false")
	}
	reqWithActor := httptest.NewRequest(http.MethodGet, "/api/volumes", nil)
	reqWithActor = reqWithActor.WithContext(authn.WithActor(reqWithActor.Context(), "alice"))
	if nilSvc.requestOwner(reqWithActor) != "" || nilSvc.requestOwner(nil) != "" {
		t.Fatal("nil Service requestOwner 应空")
	}
	if nilSvc.requestRole(reqWithActor) != "" {
		t.Fatal("nil Service requestRole 应空")
	}
	nilSvc.recordAudit(context.Background(), Event{})
	if nilSvc.settingsState() != nil || nilSvc.settingsStateDir() != "" {
		t.Fatal("nil Service settings 访问器应返回零值")
	}
	if secs, ok, err := nilSvc.collectVolumeSettings(context.Background(), nil); secs != nil || ok || err != nil {
		t.Fatalf("nil Service collectVolumeSettings 应零值: %+v %v %v", secs, ok, err)
	}
	nilSvc.auditSetting(context.Background(), "v", "cache", "success", "d")

	// 零值服务（未注入 Deps）同样安全。
	zero := &Service{}
	if zero.boundVolSet() != nil || zero.volumeAllowed("a", "v") || zero.requestRole(reqWithActor) != "" {
		t.Fatal("零值 Service 访问器应降级")
	}
	zero.recordAudit(context.Background(), Event{})
	if zero.settingsState() != nil || zero.settingsStateDir() != "" {
		t.Fatal("零值 Service settings 访问器应零值")
	}
	if secs, ok, err := zero.collectVolumeSettings(context.Background(), nil); secs != nil || ok || err != nil {
		t.Fatalf("零值 Service collectVolumeSettings 应零值: %+v %v %v", secs, ok, err)
	}
	zero.auditSetting(context.Background(), "v", "cache", "success", "d")

	// 注入后各访问器按参数委托。
	set := registry.NewSet(nil, nil, nil, nil, "main")
	t.Cleanup(func() { _ = set.Close() })
	var (
		gotOwner, gotVol, gotRole string
		gotEvent                  bool
		gotAudit                  bool
	)
	svc := &Service{d: Deps{
		VolSet:             func() *registry.Set { return set },
		VolumeAllowedFor:   func(owner, vol string) bool { gotOwner, gotVol = owner, vol; return true },
		RoleOfRequest:      func(*http.Request) string { gotRole = "admin"; return gotRole },
		EmitEvent:          func(context.Context, Event) { gotEvent = true },
		SettingsStateStore: func() state.StateStore { return localStateStoreForTest(t) },
		SettingsStateDir:   func() string { return "/settings-dir" },
		CollectVolumeSettings: func(context.Context, registry.ExternalBackend) ([]registry.VolumeSettings, bool, error) {
			return []registry.VolumeSettings{{Key: "backend"}}, true, nil
		},
		AuditSettings: func(context.Context, string, string, string, string) { gotAudit = true },
	}}
	if svc.boundVolSet() != set {
		t.Fatal("boundVolSet 应返回注入的 Set")
	}
	if !svc.volumeAllowed("alice", "vol") || gotOwner != "alice" || gotVol != "vol" {
		t.Fatalf("volumeAllowed 委托不符: %s/%s", gotOwner, gotVol)
	}
	if svc.requestOwner(reqWithActor) != "alice" {
		t.Fatalf("requestOwner 应取 actor，got %q", svc.requestOwner(reqWithActor))
	}
	if svc.requestRole(reqWithActor) != "admin" || gotRole != "admin" {
		t.Fatal("requestRole 应委托注入函数")
	}
	svc.recordAudit(context.Background(), Event{})
	if !gotEvent {
		t.Fatal("recordAudit 应委托 EmitEvent")
	}
	if svc.settingsState() == nil {
		t.Fatal("settingsState 应返回注入的 StateStore")
	}
	if svc.settingsStateDir() != "/settings-dir" {
		t.Fatalf("settingsStateDir = %q", svc.settingsStateDir())
	}
	secs, ok, err := svc.collectVolumeSettings(context.Background(), nil)
	if err != nil || !ok || len(secs) != 1 || secs[0].Key != "backend" {
		t.Fatalf("collectVolumeSettings 委托不符: %+v %v %v", secs, ok, err)
	}
	svc.auditSetting(context.Background(), "v", "cache", "success", "d")
	if !gotAudit {
		t.Fatal("auditSetting 应委托 AuditSettings")
	}
}

// TestEnsureCacheSettingsStore_BindsLocalFallback 覆盖惰性绑定各分支与「空目录不绑定」回归。
func TestEnsureCacheSettingsStore_BindsLocalFallback(t *testing.T) {
	t.Parallel()
	// nil / 零值：不 panic、不绑定。
	var nilSvc *Service
	nilSvc.EnsureCacheSettingsStore()
	zero := &Service{}
	zero.EnsureCacheSettingsStore()
	if zero.SettingsStore() != nil {
		t.Fatal("无 StateStore 且无目录时不应绑定设置存储")
	}
	// 空目录：不得用空根构造 LocalStateStore（会退化成相对 cwd 写 state）。
	emptyDir := &Service{d: Deps{SettingsStateDir: func() string { return "" }}}
	emptyDir.EnsureCacheSettingsStore()
	if emptyDir.SettingsStore() != nil {
		t.Fatal("SettingsStateDir 返回空串时不应绑定设置存储")
	}
	// 目录非空：绑定本地兜底并幂等。
	dirSvc := &Service{d: Deps{SettingsStateDir: func() string { return t.TempDir() }}}
	dirSvc.EnsureCacheSettingsStore()
	first := dirSvc.SettingsStore()
	if first == nil {
		t.Fatal("SettingsStateDir 非空应绑定设置存储")
	}
	dirSvc.EnsureCacheSettingsStore()
	if dirSvc.SettingsStore() != first {
		t.Fatal("EnsureCacheSettingsStore 应对已绑定存储幂等")
	}
	// 优先使用注入的 StateStore。
	store := localStateStoreForTest(t)
	stateSvc := &Service{d: Deps{
		SettingsStateStore: func() state.StateStore { return store },
		SettingsStateDir:   func() string { return t.TempDir() },
	}}
	stateSvc.EnsureCacheSettingsStore()
	if stateSvc.SettingsStore() == nil {
		t.Fatal("注入 StateStore 时应绑定设置存储")
	}
}

// TestCollectAllVolumeSettings_MergesAndPropagatesErrors 覆盖 cache 分区追加、无基线、
// 后端分区合并与错误传播。
func TestCollectAllVolumeSettings_MergesAndPropagatesErrors(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(*config.Config) {})
	extra := map[string]any{"cache": map[string]any{
		"enabled": true, "pool": cacheWiringTestPool, "persist_private": true,
	}}
	store := uservolume.New(t.TempDir())
	if err := store.Create("anonymous", uservolume.Volume{
		Name: "anonvol", Owner: "anonymous", Type: "webdav", Extra: extra,
	}); err != nil {
		t.Fatalf("Create anonvol: %v", err)
	}
	w.BindUserVolumeStore(store)
	volKey := volume.VolumeInstanceKey("anonymous", "anonvol")
	w.setRuntimeBinding(volKey, cacheWiringTestPool)
	if _, ok := w.Decorate(volKey, &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
		t.Fatal("anonvol 应被缓存装饰")
	}
	w.d.SettingsStateDir = func() string { return t.TempDir() }
	w.EnsureCacheSettingsStore()
	ctx := context.Background()

	// 无后端分区（deps 未注入）⇒ 只返回 cache 分区且 ok=true。
	secs, ok, err := w.CollectAllVolumeSettings(ctx, "anonvol", nil)
	if err != nil || !ok || len(secs) != 1 || secs[0].Key != CacheSettingsSection {
		t.Fatalf("仅缓存分区应合并成功: secs=%+v ok=%v err=%v", secs, ok, err)
	}
	// 有后端分区 ⇒ 后端在前、cache 追加在后。
	w.d.CollectVolumeSettings = func(context.Context, registry.ExternalBackend) ([]registry.VolumeSettings, bool, error) {
		return []registry.VolumeSettings{{Key: "backend", Label: "B"}}, true, nil
	}
	secs, ok, err = w.CollectAllVolumeSettings(ctx, "anonvol", nil)
	if err != nil || !ok || len(secs) != 2 || secs[0].Key != "backend" || secs[1].Key != CacheSettingsSection {
		t.Fatalf("后端+cache 分区分区顺序不符: %+v ok=%v err=%v", secs, ok, err)
	}
	// 后端分区错误 ⇒ 原样传播。
	boom := errors.New("backend settings down")
	w.d.CollectVolumeSettings = func(context.Context, registry.ExternalBackend) ([]registry.VolumeSettings, bool, error) {
		return nil, false, boom
	}
	if _, _, cerr := w.CollectAllVolumeSettings(ctx, "anonvol", nil); !errors.Is(cerr, boom) {
		t.Fatalf("后端分区错误应传播，got %v", cerr)
	}
	w.d.CollectVolumeSettings = nil
	// 未知卷（无缓存基线）⇒ ok=false，不追加 cache 分区。
	if sec, has, serr := w.CacheVolumeSettingsSection(ctx, "ghost"); serr != nil || has || sec.Key != "" {
		t.Fatalf("无基线卷应 ok=false: %+v %v %v", sec, has, serr)
	}
}

// TestSnapshotRestoreVolumeHandle_Adapters 覆盖不透明句柄适配层（nil/未知/外类型/有效句柄）。
func TestSnapshotRestoreVolumeHandle_Adapters(t *testing.T) {
	t.Parallel()
	var nilSvc *Service
	if nilSvc.SnapshotVolumeHandle("ghost") != nil {
		t.Fatal("nil Service 快照应 nil")
	}
	nilSvc.RestoreVolumeHandle("ghost", nil)
	nilSvc.RestoreVolumeHandle("ghost", &volumeCacheSnapshot{})

	w := newCacheWiringFixture(t, func(*config.Config) {})
	if got := w.SnapshotVolumeHandle("ghost"); got != nil {
		t.Fatalf("未知卷快照应 nil，got %+v", got)
	}
	// 外类型句柄视为空快照 ⇒ 走 ForgetVolume（不 panic）。
	w.RestoreVolumeHandle("ghost", struct{}{})
	// 已有卷（main 在 cfgVolumes 中）可生成不透明句柄并回滚。
	snap := w.SnapshotVolumeHandle("main")
	if snap == nil {
		t.Fatal("已声明卷 main 应可生成快照句柄")
	}
	w.RestoreVolumeHandle("main", snap)
	if _, ok := w.VolumeInfo("main"); !ok {
		t.Fatal("回滚后 main 卷事实应保留")
	}
	// 外类型句柄对已存在卷 ⇒ 视为空快照失效（不 panic）。
	w.RestoreVolumeHandle("main", "foreign-handle")
}

// TestVerifyViewsSnapshotAndCacheRecover 覆盖视图快照访问器与补传周期入口。
func TestVerifyViewsSnapshotAndCacheRecover(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var nilSvc *Service
	if nilSvc.VerifyViewsSnapshot() != nil {
		t.Fatal("nil Service VerifyViewsSnapshot 应 nil")
	}
	nilSvc.RunCacheRecover(ctx)
	if n, err := RunCacheRecoverOnce(ctx, nil); n != 0 || err != nil {
		t.Fatalf("空 managers 应 (0,nil)，got %d/%v", n, err)
	}
	w := newCacheWiringFixture(t, func(*config.Config) {})
	if v := w.VerifyViewsSnapshot(); v != nil {
		t.Fatalf("未绑定卷集合时视图应为 nil，got %+v", v)
	}
	// 未绑定视图 ⇒ CacheRecoverManagers 返回 nil ⇒ RunCacheRecover 安全空转。
	w.RunCacheRecover(ctx)
}

// TestStartDiskProbe_LifecycleAndCloseResources 覆盖动态盘探测启动/幂等/Close 取消 join
// 以及构造失败路径 closeResources 的资源回收。
func TestStartDiskProbe_LifecycleAndCloseResources(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(*config.Config) {})
	pool := w.PoolByName(cacheWiringTestPool)
	if pool == nil {
		t.Fatal("fixture 缓存池未打开")
	}
	w.probeTargets = []cacheProbeTarget{{pool: cacheWiringTestPool, index: 0, root: pool.Root(0)}}
	var calls atomic.Int32
	w.probeFn = func(context.Context, string) (int64, error) {
		calls.Add(1)
		return 4 << 20, nil
	}
	// nil/关闭服务安全空操作。
	var nilSvc *Service
	nilSvc.StartDiskProbe()
	w.StartDiskProbe()
	w.StartDiskProbe() // 幂等：不得起第二个 goroutine
	testutil.WaitFor(t, testutil.ScaleTimeout(5*time.Second), func() bool { return calls.Load() >= 1 })
	if calls.Load() < 1 {
		t.Fatal("StartDiskProbe 应立即探测一轮")
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close（join 探测协程）: %v", err)
	}
	w.StartDiskProbe() // closed ⇒ 空操作

	// closeResources：回收池/worker/锁且清空登记。
	w2 := newCacheWiringFixture(t, func(*config.Config) {})
	w2.closeResources()
	if len(w2.pools) != 0 || len(w2.workers) != 0 || len(w2.locks) != 0 {
		t.Fatalf("closeResources 后资源登记应清空: pools=%d workers=%d locks=%d", len(w2.pools), len(w2.workers), len(w2.locks))
	}
	if err := w2.Close(); err != nil {
		t.Fatalf("closeResources 后 Close 应幂等: %v", err)
	}
}
