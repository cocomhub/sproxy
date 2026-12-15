// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumecache

// volume_cache_ops_test.go 钉住任务 12b 的装配层运维面：
//
//   - settings 分区 `cache` 的回显（声明式基线 + 运行期覆盖 + effective_source）；
//   - 运行期开关经 `PUT .../settings/cache` 生效（关闭 ⇒ 不产生新条目，不删旧条目）；
//   - 直传完成后按路径失效缓存；
//   - 核对 worker 的生命周期（StartVerify/StopVerify 与「无卷维度不启动」的显式取舍）；
//   - 多卷共池运行期止血守卫（同池第二个启用卷返回 raw，只 Warn 一次）；
//   - 动态盘 SetAvailable（探测失败保持未知）。

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/uservolume"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/state"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// newCacheOpsHandlers 构造带卷集合（main + ext）的最小 Handlers（设置面权限门需要）。
func newCacheOpsHandlers(t *testing.T, w *Service) *Service {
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
	return withTestVolSet(w, vs)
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
func newCacheOpsFixture(t *testing.T, mutate func(*config.Config)) (*Service, *cache.CachedFS) {
	t.Helper()
	w := newCacheWiringFixture(t, func(cfg *config.Config) {
		cfg.Volumes = append(cfg.Volumes, config.VolumeConfig{
			Name: "ext", Type: "webdav", DirectLink: true, Extra: cacheWiringExtra(true),
		})
		if mutate != nil {
			mutate(cfg)
		}
	})
	raw := &extFS{files: map[string]string{"alice/user/a.bin": "hello"}}
	decorated := w.Decorate("ext", raw)
	cfs, ok := decorated.(*cache.CachedFS)
	if !ok {
		t.Fatalf("ext 应被缓存装饰，got %T", decorated)
	}
	return w, cfs
}

// TestDynamicToggle_DisableStopsCacheWrites 关闭后经**真实装饰器**读文件：不产生条目。
func TestDynamicToggle_DisableStopsCacheWrites(t *testing.T) {
	t.Parallel()
	w, cfs := newCacheOpsFixture(t, nil)
	w.BindSettingsStore(registry.NewStateSettingsStore(localStateStoreForTest(t)))
	if !cfs.Enabled() {
		t.Fatal("前置：装饰器应开启")
	}
	if ok := w.SetCacheEnabled("ext", false); !ok {
		t.Fatal("setCacheEnabled 应命中已装配的装饰器")
	}
	pool := w.PoolByName(cacheWiringTestPool)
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
	pool := w.PoolByName(cacheWiringTestPool)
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
	h.InvalidatePath("ext", ref.Path)
	if _, ok := pool.Lookup(ref); ok {
		t.Fatal("直传完成后该路径的缓存条目必须失效")
	}
}

// TestWiring_StartsAndStopsVerify 核对 worker 生命周期：单卷池启动、Close 停止。
func TestWiring_StartsAndStopsVerify(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	views := &stubVerifyViews{view: &extFS{files: map[string]string{}}}
	w.StartVerify(views)
	w.mu.Lock()
	started := len(w.verifyPools)
	w.mu.Unlock()
	if started != 1 {
		t.Fatalf("单卷池应启动核对 worker，got %d", started)
	}
	pool := w.PoolByName(cacheWiringTestPool)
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
	w := newCacheWiringFixture(t, func(cfg *config.Config) {
		cfg.Volumes = append(cfg.Volumes, config.VolumeConfig{
			Name: "off", Type: "webdav", DirectLink: true,
			Extra: map[string]any{"cache": map[string]any{"enabled": false, "pool": cacheWiringTestPool}},
		})
	})
	raw := &extFS{files: map[string]string{}}
	cfs, ok := w.Decorate("off", raw).(*cache.CachedFS)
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
	w := newCacheWiringFixture(t, func(cfg *config.Config) {
		cfg.CachePools = append(cfg.CachePools, config.CachePoolConfig{
			Name:     pool2,
			Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}},
		})
		cfg.Volumes = append(cfg.Volumes,
			config.VolumeConfig{
				Name: "on", Type: "webdav", DirectLink: true,
				Extra: map[string]any{"cache": map[string]any{"pool": cacheWiringTestPool}},
			},
			config.VolumeConfig{
				Name: "null-enabled", Type: "webdav", DirectLink: true,
				Extra: map[string]any{"cache": map[string]any{"pool": pool2, "enabled": nil}},
			},
		)
	})
	for _, name := range []string{"on", "null-enabled"} {
		raw := &extFS{files: map[string]string{}}
		cfs, ok := w.Decorate(name, raw).(*cache.CachedFS)
		if !ok {
			t.Fatalf("%s：只写 pool 的声明式基线应被装饰", name)
		}
		if !cfs.Enabled() {
			t.Fatalf("%s：enabled 缺省/null 按「声明即开启」解释", name)
		}
	}
}

// TestWiring_VerifyStartsForDecoratedVolumes 每个池的被装饰卷都启动核对
// （StatFunc 以 EntryRef 为参数、按 ref.Volume 路由到正确卷视图，I2）。用两个池各放
// 一个卷表达「多个被装饰卷并存」。
func TestWiring_VerifyStartsForDecoratedVolumes(t *testing.T) {
	t.Parallel()
	const pool2 = "pool2"
	w := newCacheWiringFixture(t, func(cfg *config.Config) {
		cfg.CachePools = append(cfg.CachePools, config.CachePoolConfig{
			Name:     pool2,
			Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}},
		})
		cfg.Volumes = append(cfg.Volumes,
			config.VolumeConfig{Name: "e1", Type: "webdav", DirectLink: true, Extra: map[string]any{
				"cache": map[string]any{"enabled": true, "pool": cacheWiringTestPool, "persist_private": true},
			}},
			config.VolumeConfig{Name: "e2", Type: "webdav", DirectLink: true, Extra: map[string]any{
				"cache": map[string]any{"enabled": true, "pool": pool2, "persist_private": true},
			}},
		)
	})
	raw := &extFS{files: map[string]string{}}
	if _, ok := w.Decorate("e1", raw).(*cache.CachedFS); !ok {
		t.Fatal("e1 应被装饰")
	}
	if _, ok := w.Decorate("e2", raw).(*cache.CachedFS); !ok {
		t.Fatal("e2 应被装饰")
	}
	views := &stubVerifyViews{view: &extFS{files: map[string]string{}}}
	w.StartVerify(views)
	for pool, want := range map[string]string{cacheWiringTestPool: "e1", pool2: "e2"} {
		if bound, running, _ := w.verifyBinding(pool); !running || bound != want {
			t.Fatalf("池 %q 的核对应启动并登记 %q（bound=%q running=%v）", pool, want, bound, running)
		}
		if p := w.PoolByName(pool); p == nil || !p.VerifyRunning() {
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
	store := uservolume.New(t.TempDir())
	for _, name := range []string{"uv-a", "uv-b"} {
		if err := store.Create("alice", uservolume.Volume{
			Name: name, Owner: "alice", Type: "webdav", Extra: cacheWiringExtra(true),
		}); err != nil {
			t.Fatalf("Create %s: %v", name, err)
		}
	}
	w := newCacheWiringFixture(t, nil)
	w.BindUserVolumeStore(store)
	views := &stubVerifyViews{byVolume: map[string]*extFS{
		"uv-a": {files: map[string]string{"alice/user/a.bin": "aaaaa"}},
		"uv-b": {files: map[string]string{"alice/user/b.bin": "bbbbbbb"}},
	}}
	w.StartVerify(views)
	if _, ok := w.Decorate("uv-a", &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
		t.Fatal("uv-a 应被装饰")
	}
	pool := w.PoolByName(cacheWiringTestPool)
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
	w := newCacheWiringFixture(t, func(cfg *config.Config) {
		cfg.Volumes = append(cfg.Volumes,
			config.VolumeConfig{Name: "ext1", Type: "webdav", DirectLink: true, Extra: cacheWiringExtra(true)},
			// 同池声明但未开缓存（无 extra.cache）⇒ 不装饰。
			config.VolumeConfig{Name: "nocache1", Type: "webdav"},
		)
	})
	raw := &extFS{files: map[string]string{}}
	if _, ok := w.Decorate("ext1", raw).(*cache.CachedFS); !ok {
		t.Fatal("ext1 应被装饰")
	}
	other := &extFS{files: map[string]string{}}
	if got := w.Decorate("nocache1", other); got != other {
		t.Fatalf("未声明 extra.cache 的卷不应被装饰（got %T）", got)
	}
	views := &stubVerifyViews{view: &extFS{files: map[string]string{}}}
	w.StartVerify(views)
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
	store := uservolume.New(t.TempDir())
	if err := store.Create("alice", uservolume.Volume{
		Name: "uv-verify", Owner: "alice", Type: "webdav", Extra: cacheWiringExtra(true),
	}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	w := newCacheWiringFixture(t, nil) // 声明集合为空（只有本地卷，不计入池）
	w.BindUserVolumeStore(store)
	views := &stubVerifyViews{view: &extFS{files: map[string]string{}}}
	w.StartVerify(views) // 绑定视图（此刻无装饰卷）
	raw := &extFS{files: map[string]string{}}
	if _, ok := w.Decorate("uv-verify", raw).(*cache.CachedFS); !ok {
		t.Fatal("用户卷应被装饰")
	}
	w.mu.Lock()
	_, started := w.verifyPools[cacheWiringTestPool]
	w.mu.Unlock()
	if !started {
		t.Fatal("用户卷专用池应在卷被装饰后启动核对（unverified 才能收敛）")
	}
}

// TestWiring_SecondVolumeSamePoolDecorated 用户卷专用池（declared==0）里第二个卷同样被
// 装饰（布局 v1 物理路径含卷名段，同池多卷受支持，无「跳过」守卫）。
func TestWiring_SecondVolumeSamePoolDecorated(t *testing.T) {
	t.Parallel()
	store := uservolume.New(t.TempDir())
	for _, name := range []string{"uv-a", "uv-b"} {
		if err := store.Create("alice", uservolume.Volume{
			Name: name, Owner: "alice", Type: "webdav", Extra: cacheWiringExtra(true),
		}); err != nil {
			t.Fatalf("Create %s: %v", name, err)
		}
	}
	w := newCacheWiringFixture(t, nil)
	w.BindUserVolumeStore(store)
	w.StartVerify(&stubVerifyViews{view: &extFS{files: map[string]string{}}})

	if _, ok := w.Decorate("uv-a", &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
		t.Fatal("uv-a 应被装饰")
	}
	if _, ok := w.Decorate("uv-b", &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
		t.Fatal("uv-b 应与 uv-a 同池且同样被装饰（布局 v1 允许一池多卷）")
	}
	if got := w.decoratedVolumesForPool(cacheWiringTestPool); len(got) != 2 {
		t.Fatalf("两卷都应登记为被装饰卷，got %v", got)
	}
}

// TestWiring_VerifyKeepsRunningWhenSecondVolumeJoins 第二个不同池的卷加入后各池核对独立
// 运行并登记各自的卷（StatFunc 按 ref.Volume 路由，不再有「B 的 rel 打到 A 后端」的误删
// 风险）。用两个池各一个卷表达「多池并存」。
func TestWiring_VerifyKeepsRunningWhenSecondVolumeJoins(t *testing.T) {
	t.Parallel()
	const pool2 = "pool2"
	store := uservolume.New(t.TempDir())
	extras := map[string]map[string]any{
		"uv-a": {"cache": map[string]any{"enabled": true, "pool": cacheWiringTestPool, "persist_private": true}},
		"uv-b": {"cache": map[string]any{"enabled": true, "pool": pool2, "persist_private": true}},
	}
	for _, name := range []string{"uv-a", "uv-b"} {
		if err := store.Create("alice", uservolume.Volume{
			Name: name, Owner: "alice", Type: "webdav", Extra: extras[name],
		}); err != nil {
			t.Fatalf("Create %s: %v", name, err)
		}
	}
	w := newCacheWiringFixture(t, func(cfg *config.Config) {
		cfg.CachePools = append(cfg.CachePools, config.CachePoolConfig{
			Name:     pool2,
			Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}},
		})
	})
	w.BindUserVolumeStore(store)
	views := &stubVerifyViews{byVolume: map[string]*extFS{
		"uv-a": {files: map[string]string{}},
		"uv-b": {files: map[string]string{}},
	}}
	w.StartVerify(views) // 绑定视图（此刻无装饰卷）

	raw := &extFS{files: map[string]string{}}
	if _, ok := w.Decorate("uv-a", raw).(*cache.CachedFS); !ok {
		t.Fatal("uv-a 应被装饰")
	}
	if bound, running, _ := w.verifyBinding(cacheWiringTestPool); !running || bound != "uv-a" {
		t.Fatalf("前置：worker 应绑定 uv-a（bound=%q running=%v）", bound, running)
	}

	// 第二个卷（另一池）晚加入 ⇒ 各自核对保持运行并登记。
	if _, ok := w.Decorate("uv-b", &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
		t.Fatal("uv-b 应被装饰")
	}
	if bound, running, _ := w.verifyBinding(pool2); !running || bound != "uv-b" {
		t.Fatalf("第二池的核对应启动并登记 uv-b（bound=%q running=%v）", bound, running)
	}
	if bound, running, _ := w.verifyBinding(cacheWiringTestPool); !running || bound != "uv-a" {
		t.Fatalf("首池核对应保持运行（bound=%q running=%v）", bound, running)
	}
	for _, pool := range []string{cacheWiringTestPool, pool2} {
		if p := w.PoolByName(pool); p == nil || !p.VerifyRunning() {
			t.Fatalf("池 %q 的 worker 必须仍在运行", pool)
		}
	}
}

// TestWiring_VerifyReevaluatesAfterForgetVolume 卷删除（含同名重建）后必须按池重估：
// 0 卷停、1 卷按当前 FS 视图（重新）绑定启动、>1 停。
func TestWiring_VerifyReevaluatesAfterForgetVolume(t *testing.T) {
	t.Parallel()
	store := uservolume.New(t.TempDir())
	for _, name := range []string{"uv-a", "uv-b"} {
		if err := store.Create("alice", uservolume.Volume{
			Name: name, Owner: "alice", Type: "webdav", Extra: cacheWiringExtra(true),
		}); err != nil {
			t.Fatalf("Create %s: %v", name, err)
		}
	}
	w := newCacheWiringFixture(t, nil)
	w.BindUserVolumeStore(store)
	views := &stubVerifyViews{byVolume: map[string]*extFS{
		"uv-a": {files: map[string]string{}},
		"uv-b": {files: map[string]string{}},
	}}
	w.StartVerify(views)

	if _, ok := w.Decorate("uv-a", &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
		t.Fatal("uv-a 应被装饰")
	}
	if _, running, _ := w.verifyBinding(cacheWiringTestPool); !running {
		t.Fatal("前置：单卷应已启动 worker")
	}

	// ① 删除唯一装饰卷 ⇒ 0 卷，worker 停止。
	w.ForgetVolume("uv-a")
	if _, running, _ := w.verifyBinding(cacheWiringTestPool); running {
		t.Fatal("0 个装饰卷时核对登记必须注销")
	}
	if pool := w.PoolByName(cacheWiringTestPool); pool == nil || pool.VerifyRunning() {
		t.Fatal("0 个装饰卷时 worker 必须真正退出")
	}

	// ② 同名重建 ⇒ 1 卷，按新视图重新绑定启动。
	if _, ok := w.Decorate("uv-a", &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
		t.Fatal("重建 uv-a 应被装饰")
	}
	if bound, running, _ := w.verifyBinding(cacheWiringTestPool); !running || bound != "uv-a" {
		t.Fatalf("重建后应重新启动并绑定 uv-a（bound=%q running=%v）", bound, running)
	}
	if pool := w.PoolByName(cacheWiringTestPool); pool == nil || !pool.VerifyRunning() {
		t.Fatal("重建后 worker 必须真正运行")
	}

	// ③ 卷删除后同池名额释放 ⇒ 另一个卷可以装饰并接管核对（守卫不残留）。
	w.ForgetVolume("uv-a")
	if _, running, _ := w.verifyBinding(cacheWiringTestPool); running {
		t.Fatal("卷删除后核对登记必须注销")
	}
	if _, ok := w.Decorate("uv-b", &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
		t.Fatal("池名额释放后 uv-b 应可被装饰")
	}
	if bound, running, _ := w.verifyBinding(cacheWiringTestPool); !running || bound != "uv-b" {
		t.Fatalf("uv-b 接管后核对应重新启动并绑定它（bound=%q running=%v）", bound, running)
	}
	if pool := w.PoolByName(cacheWiringTestPool); pool == nil || !pool.VerifyRunning() {
		t.Fatal("uv-b 接管后 worker 必须仍在运行")
	}
}

// TestWiring_MultiVolumeAllDecoratedUnderConcurrency 并发装饰同池多卷时全部成功（布局 v1
// 支持多卷共池，不再有「独占名额」守卫）；核对登记最终绑定完整卷集合。
func TestWiring_MultiVolumeAllDecoratedUnderConcurrency(t *testing.T) {
	t.Parallel()
	store := uservolume.New(t.TempDir())
	names := []string{"uv-1", "uv-2", "uv-3", "uv-4"}
	for _, name := range names {
		if err := store.Create("alice", uservolume.Volume{
			Name: name, Owner: "alice", Type: "webdav", Extra: cacheWiringExtra(true),
		}); err != nil {
			t.Fatalf("Create %s: %v", name, err)
		}
	}
	w := newCacheWiringFixture(t, nil)
	w.BindUserVolumeStore(store)
	views := &stubVerifyViews{byVolume: map[string]*extFS{}}
	for _, name := range names {
		views.byVolume[name] = &extFS{files: map[string]string{}}
	}
	w.StartVerify(views)

	var wg sync.WaitGroup
	for _, name := range names {
		wg.Add(1)
		go func(n string) {
			defer wg.Done()
			if _, ok := w.Decorate(n, &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
				t.Errorf("%s 应被装饰（同池多卷受支持）", n)
			}
		}(name)
	}
	wg.Wait()

	pool := w.PoolByName(cacheWiringTestPool)
	if pool == nil {
		t.Fatal("池未打开")
	}
	decorated := w.decoratedVolumesForPool(cacheWiringTestPool)
	if len(decorated) != len(names) {
		t.Fatalf("同池多卷应全部被装饰，got %v", decorated)
	}
	if bound, running, _ := w.verifyBinding(cacheWiringTestPool); !running || bound != strings.Join(decorated, ",") {
		t.Fatalf("核对登记必须绑定完整卷集合（bound=%q running=%v decorated=%v）", bound, running, decorated)
	}
	if !pool.VerifyRunning() {
		t.Fatal("多卷共池的核对 worker 必须运行")
	}
}

// TestWiring_VerifyReconcileConvergesUnderConcurrency 并发驱动同一池的核对重估（多卷共池：
// 注入两个已装饰卷），最终态应自洽：worker 运行且绑定完整卷集合。
//
// 本用例只作**最终态自洽的回归护栏**（worker 运行且绑定完整卷集合）：注入后卷集合稳定、
// `StartVerify` 幂等且 `registerVerifyPool` 由 `w.mu` 串行，去掉 `verifyPoolLock` 后
// 本用例在多数调度下仍会通过 ⇒ **不覆盖该锁的必要性**（该锁防的是「快照后卷集合变化」的
// 交错，确定性复现需在临界区内注入变更，当前未做）。
func TestWiring_VerifyReconcileConvergesUnderConcurrency(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *config.Config) {
		cfg.Volumes = append(cfg.Volumes,
			config.VolumeConfig{Name: "v1", Type: "webdav", DirectLink: true, Extra: cacheWiringExtra(true)},
			config.VolumeConfig{Name: "v2", Type: "webdav", DirectLink: true, Extra: cacheWiringExtra(true)},
		)
	})
	pool := w.PoolByName(cacheWiringTestPool)
	if pool == nil {
		t.Fatal("池未打开")
	}
	views := &stubVerifyViews{view: &extFS{files: map[string]string{}}}
	w.StartVerify(views)
	// 直接注入两个已装饰卷（等价于正常装配后的多卷共池状态）。
	for _, name := range []string{"v1", "v2"} {
		cfs, err := cache.NewCachedFS(&extFS{files: map[string]string{}}, pool, cache.FSOptions{
			Volume: name,
			Policy: mustCachePolicy(t, w, name),
			Entry:  cache.EntryContext{Private: true},
		})
		if err != nil {
			t.Fatalf("NewCachedFS(%s): %v", name, err)
		}
		w.rememberCachedFS(name, cfs, nil)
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

// TestWiring_SnapshotRestoreKeepsExistingVolume 直接锁定快照/恢复机制：失败尝试覆盖
// 卷事实/装饰器后，按快照恢复必须还原既有卷（extra/装饰器/核对绑定）。
func TestWiring_SnapshotRestoreKeepsExistingVolume(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, nil)
	views := &stubVerifyViews{view: &extFS{files: map[string]string{}}}
	w.StartVerify(views)

	w.NoteVolume("bob", volume.Volume{Name: "shared", Type: "webdav", DirectLink: true, Extra: cacheWiringExtra(true)})
	before := w.Decorate("shared", &extFS{files: map[string]string{}}).(*cache.CachedFS)
	if before == nil {
		t.Fatal("前置：既有卷应被装饰")
	}
	pool := w.PoolByName(cacheWiringTestPool)
	if pool == nil || !pool.VerifyRunning() {
		t.Fatal("前置：既有卷核对 worker 应运行")
	}
	snap := w.SnapshotVolume("shared")
	if snap == nil {
		t.Fatal("既有登记应产生非空快照")
	}

	// 模拟失败尝试：覆盖卷事实并换一个装饰器实例（liveCFS 被替换）。
	w.NoteVolume("alice", volume.Volume{Name: "shared", Type: "webdav", DirectLink: true, Extra: cacheWiringExtra(false)})
	if got := w.Decorate("shared", &extFS{files: map[string]string{}}); got == syncpkg.FS(before) {
		t.Fatal("前置：失败尝试应替换装饰器实例")
	}

	// 回滚：恢复既有事实/装饰器，并保留 worker。
	w.RestoreVolume("shared", snap)
	if got := w.CachedFSForTest("shared"); got != before {
		t.Fatal("恢复后装饰器必须是既有实例")
	}
	info, ok := w.VolumeInfo("shared")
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
// 用途：锁定核对 Stat 必须下探 `sync.Innermost`——`CachedFS.Stat` 对 `awaiting_upload` 会
// 合成元信息，直接 `view.Stat` 在「核候选排除 awaiting_upload」之外没有结构性保证；未来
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
	w := newCacheWiringFixture(t, func(cfg *config.Config) {
		// 动态盘：max_bytes<=0（按物理可用量）。
		cfg.CachePools[0].Storages[0].MaxBytes = 0
	})
	pool := w.PoolByName(cacheWiringTestPool)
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

// TestDynamicProbeTargets_OnlyDynamicDisks 探测目标 = 仅动态盘（max_bytes<=0），
// 索引与池内 `Storage.Index` 同源（位置序）。
func TestDynamicProbeTargets_OnlyDynamicDisks(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *config.Config) {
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

// conflictSettingsStore 每次 Save 都返回版本冲突（覆盖 409 映射）。
type conflictSettingsStore struct{}

func (conflictSettingsStore) Load(context.Context, string) (json.RawMessage, int64, error) {
	return nil, 0, nil
}
func (conflictSettingsStore) Save(context.Context, string, json.RawMessage, int64) (int64, error) {
	return 0, registry.ErrSettingsVersionConflict
}
func (conflictSettingsStore) Delete(context.Context, string) error { return nil }

// stubVerifyViews 是 CacheVerifyViews 的替身（固定返回同一卷视图）。
type stubVerifyViews struct {
	view     *extFS
	byVolume map[string]*extFS
	// entry 是「按卷返回任意 FS 替身」的扩展（如返回空条目的 Stat 替身）。
	entry syncpkg.FS
}

func (s *stubVerifyViews) VolumeView(name string, _ registry.ViewUse) (syncpkg.FS, bool) {
	if s.entry != nil {
		return s.entry, true
	}
	if fs := s.byVolume[name]; fs != nil {
		return fs, true
	}
	if s.view == nil {
		return nil, false
	}
	return s.view, true
}

// 编译期断言：wiring 的后台接线不依赖 *registry.Set 具体类型（窄接口即可测试）。
var _ CacheVerifyViews = (*stubVerifyViews)(nil)

// errProbeFailed 是动态盘探测失败的注入错误。
var errProbeFailed = errors.New("探测失败")

// storeCacheAwaitingUpload 在给定池里落一条 awaiting_upload 条目（构造「待补传的唯一本地副本」）。
func storeCacheAwaitingUpload(t *testing.T, pool *cache.Pool, ref cache.EntryRef, data []byte) {
	t.Helper()
	storeCacheEntry(t, pool, ref, data, cache.StateAwaitingUpload)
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

// TestWiring_DisableRecyclesResources 锁定 P3-1：装配失败路径必须走完整 Close（回收池/
// worker/文件锁），不能只摘进程级装饰器——泄漏的池句柄与 cache 盘锁会挡住下一次启动。
func TestWiring_DisableRecyclesResources(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, nil)
	if w.PoolByName(cacheWiringTestPool) == nil {
		t.Fatal("前置：池应已打开")
	}
	w.Disable()
	if w.PoolByName(cacheWiringTestPool) != nil {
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
	w2.BindVolumeSet(vs)
	w2.StartVerify(&stubVerifyViews{view: &extFS{files: map[string]string{}}})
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
