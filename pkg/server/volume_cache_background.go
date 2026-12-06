// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// volume_cache_background.go 是缓存池的两类**后台运维接线**（任务 12b）：
//
//  1. 动态盘可用空间探测：`storages[].max_bytes<=0` 的盘按物理可用量选盘，必须周期性
//     `Pool.SetAvailable`（探测失败回填 -1 = 未知，绝不把「探测不到」误判成「已满」）。
//  2. 新鲜度核对 worker：按池 `ttl_verify` / `verify_budget` 启停，`StatFunc` 走
//     `VolumeView(ViewUser).Stat`；后端不提供稳定 mtime ⇒ 恒返回 0（只有大小判据，
//     见 pkg/volume/cache/verify.go 的残留盲区说明）。
//
// 两者都由装配层显式启停（库内不拉裸 goroutine），Close 统一收回。

package server

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/ops"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// cacheVerifyViews 是核对 worker 取卷视图的最小依赖面（`*registry.Set` 天然实现）。
//
// 只收窄到 `VolumeView`：核对只需要只读 Stat，不应拿到整份卷集合去改装配态。
type cacheVerifyViews interface {
	VolumeView(name string, use registry.ViewUse) (syncpkg.FS, bool)
}

// verifyViewsSnapshot 返回已绑定的卷视图来源（未绑定/已关闭 ⇒ nil）。
//
// 供装配层在构造启动恢复入口（awaiting_upload 补传）时取同一视图句柄：补传的 Stat 与
// WriteFile 必须与用户读路径同源，避免两套视图漂移。
func (w *cacheWiring) verifyViewsSnapshot() cacheVerifyViews {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.verifyViews
}

// dynamicProbeTargets 汇总需周期探测的动态盘（装配期一次计算，之后只读）。
func (w *cacheWiring) dynamicProbeTargets() []cacheProbeTarget {
	if w == nil || w.cfg == nil {
		return nil
	}
	var out []cacheProbeTarget
	for i := range w.cfg.CachePools {
		p := &w.cfg.CachePools[i]
		for j := range p.Storages {
			if p.Storages[j].MaxBytes > 0 {
				continue // 固定盘：限额已知，不需要探测
			}
			out = append(out, cacheProbeTarget{pool: p.Name, index: j, root: p.Storages[j].Path})
		}
	}
	return out
}

// startDiskProbe 启动动态盘探测循环（非阻塞、幂等）。无动态盘 ⇒ 空操作。
func (w *cacheWiring) startDiskProbe() {
	if w == nil {
		return
	}
	w.mu.Lock()
	if w.closed || w.probeStarted || len(w.probeTargets) == 0 {
		w.mu.Unlock()
		return
	}
	w.probeStarted = true
	ctx, cancel := context.WithCancel(context.Background())
	w.probeCancel = cancel
	w.probeWG.Add(1)
	w.mu.Unlock()
	go func() {
		defer w.probeWG.Done()
		w.probeLoop(ctx)
	}()
}

// probeLoop 立即探测一轮，之后按 cacheProbeInterval 周期探测，ctx 取消即退出。
func (w *cacheWiring) probeLoop(ctx context.Context) {
	w.probeDynamicOnce(ctx)
	ticker := time.NewTicker(cacheProbeInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.probeDynamicOnce(ctx)
		}
	}
}

// probeDynamicOnce 对全部动态盘探测一次并回填选盘器（探测失败 ⇒ 未知）。
func (w *cacheWiring) probeDynamicOnce(ctx context.Context) {
	for _, t := range w.probeTargets {
		pool := w.PoolByName(t.pool)
		if pool == nil {
			continue
		}
		if pool.Root(t.index) == "" {
			// 该盘启动时根目录不可打开（已从池中排除）：探测结果无处可记，跳过以免周期告警。
			continue
		}
		available, err := w.probeAvailable(ctx, t.root)
		if err != nil {
			// 失败保持「未知」（-1）：绝不用 0 把「探测不到」误判为「已满」。
			_ = pool.SetAvailable(t.index, -1)
			continue
		}
		if serr := pool.SetAvailable(t.index, available); serr != nil {
			w.log.Warn("缓存盘可用空间回填失败", "pool", t.pool, "storage", t.index, "error", serr)
		}
	}
}

// probeAvailable 返回目录所在盘的可用字节（物理可用量，非总空闲）。
func (w *cacheWiring) probeAvailable(ctx context.Context, root string) (int64, error) {
	if w.probeFn != nil {
		return w.probeFn(ctx, root)
	}
	// 复用服务端既有的平台探测（Unix Statfs / Windows GetDiskFreeSpaceEx）：
	// 同一实现避免两份平台分支漂移（R19 无关；这是本地磁盘调用，不是 HTTP）。
	_, free, _, err := ops.DiskStats(ctx, root, w.log)
	if err != nil {
		return 0, err
	}
	return free, nil
}

// startVerify 按池 `ttl_verify`/`verify_budget` 启动新鲜度核对 worker（幂等）。
//
// 卷路由：`cache.StatFunc` 以 **EntryRef**（含 Volume）为参数，实现按 `ref.Volume` 动态取
// `VolumeView` 路由（I2）——因此**多卷共池同样可核对**，单卷/多卷只在启动时判断「是否有
// 至少一个实际被装饰的卷」。
//
// 判据用 **`liveCFS`（实际被装饰的卷）**而不是 `volList`（声明集合）：声明了但未装饰的卷
// （私密卷未 persist_private、池被禁用等）没有缓存条目，把它们计入会让同池的另一个可缓存
// 卷被误判为「多卷」。运行期新建/恢复的用户卷在装饰登记时经 `tryStartVerifyVolume` 再次
// 尝试（`declared==0` 的用户卷专用池因此也能收敛）。
func (w *cacheWiring) startVerify(views cacheVerifyViews) {
	if w == nil || views == nil {
		return
	}
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return
	}
	// 视图对象被替换（重绑卷集合）⇒ 已运行 worker 的 Stat 绑定旧对象，必须停掉重估。
	restart := w.verifyViews != nil && !sameVerifyViews(w.verifyViews, views)
	var stopPools map[string]*cache.Pool
	if restart {
		stopPools = w.verifyPools
		w.verifyPools = nil
		w.verifyVolume = nil
	}
	w.verifyViews = views
	names := make([]string, 0, len(w.liveCFS))
	for name := range w.liveCFS {
		names = append(names, name)
	}
	pools := make(map[string]struct{}, len(w.pools))
	for name := range w.pools {
		pools[name] = struct{}{}
	}
	w.mu.Unlock()
	for _, pool := range stopPools {
		pool.StopVerify()
	}
	for _, name := range names {
		w.tryStartVerifyVolume(name)
	}
	// 没有任何「实际被装饰卷」的空池：显式说明不核对（否则运维会以为重启后 unverified
	// 会自动收敛）。用户卷专用池（`declared==0`）之后随卷恢复/新建再尝试启动。
	for poolName := range pools {
		if len(w.decoratedVolumesForPool(poolName)) == 0 && len(w.volList[poolName]) == 0 {
			w.warnVerifyOnce("empty:"+poolName,
				"缓存池未声明任何卷且当前没有已装饰卷：新鲜度核对不启动（重启后 unverified 不会自动收敛；卷恢复/新建后会自动尝试）",
				"pool", poolName)
		}
	}
}

// sameVerifyViews 报告两个视图来源是否是同一对象（接口不可比较时的兜底走「视为不同」，
// 宁可多重启一次 worker，也不让它在旧视图上继续 Stat）。
func sameVerifyViews(a, b cacheVerifyViews) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	va, vb := reflect.ValueOf(a), reflect.ValueOf(b)
	if va.Kind() != reflect.Pointer || vb.Kind() != reflect.Pointer || va.Type() != vb.Type() {
		return false
	}
	return va.Pointer() == vb.Pointer()
}

// tryStartVerifyVolume 在某个卷被缓存装饰后尝试为它所在的池启动核对（幂等）。
//
// 用于运行期新建卷与重启恢复的用户卷（它们晚于 `bindVolumeSet` 才被装饰）。
func (w *cacheWiring) tryStartVerifyVolume(name string) {
	w.mu.Lock()
	views := w.verifyViews
	closed := w.closed
	w.mu.Unlock()
	if closed || views == nil {
		return
	}
	ex, ok := w.CacheBaseline(name)
	if !ok {
		return
	}
	w.reconcileVerifyPool(ex.Pool, views)
}

// reconcileVerifyPool 按池**重估**核对接线（唯一判定入口，幂等、按池串行）。
//
// 判定必须与「worker 是否已运行」无关地先看当前实际被装饰卷集合：
//   - 0 卷：无可核对对象（已运行则停掉，避免 worker 持着已被移除卷的 FS 视图空转）；
//   - ≥1 卷：启动/保留（StatFunc 以 EntryRef 为参数，按 ref.Volume 路由 ⇒ 多卷共池安全）。
//
// 启动后 worker 绑定的是**视图来源对象**而非单个卷：`VolumeView` 在每次 Stat 时按条目所属
// 卷解析，因此运行期新增/删除卷无需重启 worker（多卷池的 unverified 也能收敛，I2）。
//
// **按池互斥（审查 TOCTOU）**：`快照 → 决策 → Start/Stop → 登记` 全在同一把 per-pool 锁内。
// 否则两次并发重估会各自看到旧快照或互相把对方刚启动的 worker 停掉。锁序：
// poolVerifyMu → w.mu（持有验证锁时仍可安全取卷事实/登记，`cacheBaseline`/
// `decoratedVolumesForPool` 内部再取 w.mu 不构成反向）。
func (w *cacheWiring) reconcileVerifyPool(poolName string, views cacheVerifyViews) {
	if w == nil || views == nil {
		return
	}
	pool := w.PoolByName(poolName)
	if pool == nil {
		return
	}
	mu := w.verifyPoolLock(poolName)
	mu.Lock()
	defer mu.Unlock()
	vols := w.decoratedVolumesForPool(poolName)
	if len(vols) == 0 {
		if w.unregisterVerifyPool(poolName) {
			pool.StopVerify()
		}
		return
	}
	// 已运行的 worker 绑定的是同一组实际被装饰卷 ⇒ 保持不变；卷集合变化（晚加入/删除/
	// 同名重建换了 FS 视图）⇒ 停旧启新（旧 worker 可能持旧视图 Stat 新卷路径而误删条目）。
	boundVols := strings.Join(vols, ",")
	if bound, running, ok := w.verifyBinding(poolName); running {
		if ok && bound == boundVols {
			return
		}
		w.unregisterVerifyPool(poolName)
		pool.StopVerify()
	}
	interval, budget := w.verifySchedule(poolName)
	pool.StartVerify(context.Background(), interval, budget, cacheVerifyStat(views), w.cacheTTLFunc())
	w.registerVerifyPool(poolName, pool, boundVols)
}

// cacheTTLFunc 构造核对用的**条目级到期周期**回调（`policy[].ttl` 的接线点）。
//
// 每次判定现算（不把 TTL 固化到 worker 启动时刻）：`policyFor` 按 (池, 卷, allowPrivate)
// 缓存编译后的 Policy，命中判定是常量级热路径。未声明缓存 / 未知卷 / 本地卷 / 封装卷 /
// 策略不可用 ⇒ 0（退回池核对周期，零回归）。
func (w *cacheWiring) cacheTTLFunc() cache.TTLFunc {
	return func(ref cache.EntryRef, size int64) time.Duration {
		return w.policyTTL(ref.Volume, ref.Path, size)
	}
}

// policyTTL 返回某卷条目在缓存策略层的 TTL（0 = 不额外限制：每轮都是候选，节流由池 `ttl_verify` 承担）。
func (w *cacheWiring) policyTTL(volumeName, rel string, size int64) time.Duration {
	if w == nil || w.cfg == nil {
		return 0
	}
	info, ok := w.volumeInfo(volumeName)
	if !ok || info.typ == "" || info.typ == volume.TypeLocal || info.enclosure || isCacheWrapperType(info.typ) {
		return 0
	}
	ex, configured, err := volumeCacheExtra(volumeName, info.extra)
	if err != nil || !configured || strings.TrimSpace(ex.Pool) == "" {
		return 0
	}
	policy, perr := w.policyFor(ex.Pool, volumeName, ex.PersistPrivate, w.cipherPrefixesProvider(volumeName))
	if perr != nil {
		return 0
	}
	ctx := cache.EntryContext{Private: volumeTypePrivate(info.typ, info.directLink)}
	return policy.Decide(rel, size, ctx).TTL
}

// verifyPoolLock 返回某池的核对接线互斥锁（懒建，按池名分片）。
func (w *cacheWiring) verifyPoolLock(poolName string) *sync.Mutex {
	w.verifyMu.Lock()
	defer w.verifyMu.Unlock()
	if w.verifyPoolMu == nil {
		w.verifyPoolMu = map[string]*sync.Mutex{}
	}
	mu := w.verifyPoolMu[poolName]
	if mu == nil {
		mu = &sync.Mutex{}
		w.verifyPoolMu[poolName] = mu
	}
	return mu
}

// verifyBinding 返回某池当前登记的 worker 绑定卷与是否在运行。
func (w *cacheWiring) verifyBinding(poolName string) (volName string, running, known bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, running = w.verifyPools[poolName]
	volName, known = w.verifyVolume[poolName]
	return volName, running, known
}

// unregisterVerifyPool 注销某池的核对登记；返回此前是否登记过。
func (w *cacheWiring) unregisterVerifyPool(poolName string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, running := w.verifyPools[poolName]; !running {
		return false
	}
	delete(w.verifyPools, poolName)
	delete(w.verifyVolume, poolName)
	return true
}

// verifySchedule 返回池的核对周期与预算（`ttl_verify<=0` 用缺省周期；budget 0 = 自动）。
func (w *cacheWiring) verifySchedule(poolName string) (time.Duration, int) {
	interval, budget := cache.DefaultVerifyInterval, 0
	if w.cfg == nil {
		return interval, budget
	}
	if pc, ok := w.cfg.CachePoolByName(poolName); ok {
		if pc.TTLVerify > 0 {
			interval = pc.TTLVerify
		}
		budget = pc.VerifyBudget
	}
	return interval, budget
}

// registerVerifyPool 登记已启动的核对池与它绑定的卷（已关闭则不登记）。
func (w *cacheWiring) registerVerifyPool(poolName string, pool *cache.Pool, volName string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return
	}
	if w.verifyPools == nil {
		w.verifyPools = map[string]*cache.Pool{}
	}
	if w.verifyVolume == nil {
		w.verifyVolume = map[string]string{}
	}
	w.verifyPools[poolName] = pool
	w.verifyVolume[poolName] = volName
}

// decoratedVolumesForPool 返回「当前实际被缓存装饰且引用该池」的卷名快照（排序稳定）。
func (w *cacheWiring) decoratedVolumesForPool(poolName string) []string {
	w.mu.Lock()
	names := make([]string, 0, len(w.liveCFS))
	for name := range w.liveCFS {
		names = append(names, name)
	}
	w.mu.Unlock()
	out := make([]string, 0, len(names))
	for _, name := range names {
		// 用 shape 判定（不含多卷守卫）：守卫自身依赖本枚举，查守卫会无限递归。
		if ex, ok := w.cacheBaselineShape(name); ok && ex.Pool == poolName {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// warnVerifyOnce 是核对接线的一次性告警（按 key 去重）。
func (w *cacheWiring) warnVerifyOnce(key, msg string, args ...any) {
	if _, loaded := w.warned.LoadOrStore("verify:"+key, struct{}{}); loaded {
		return
	}
	w.log.Warn(msg, args...)
}

// stopVerify 停止全部核对 worker（幂等；Close 与 reconcile 前的收口共用这一实现）。
//
// 注销登记、停 worker、清卷视图三件事必须一起做：只停 worker 而留着 `verifyViews` 会让
// 后续 `cacheBaseline`/重估分支误以为接线仍在（P3-3：Close 此前有第二份「只 StopVerify」循环）。
func (w *cacheWiring) stopVerify() {
	if w == nil {
		return
	}
	w.mu.Lock()
	pools := w.verifyPools
	w.verifyPools = nil
	w.verifyVolume = nil
	w.verifyViews = nil
	w.mu.Unlock()
	for _, pool := range pools {
		pool.StopVerify()
	}
}

// cacheVerifyStat 构造核对用的远端 Stat 回调。
//
// 契约（与 cache.StatFunc 对齐：参数是含 Volume 的 EntryRef）：
//   - 按 `ref.Volume` 经 `views.VolumeView` 解析对应卷视图（多卷共池正确路由，I2）；
//   - 远端不存在（Stat 返回 nil）⇒ `fs.ErrNotExist`（其他错误原样返回 ⇒ 条目保留）；
//   - mtime 恒返回 0：后端普遍不提供**稳定** mtime（有的按请求时间生成），把抖动值当
//     基线会让条目被反复判陈旧并删除（任务 11.5 审查 I-2）；
//   - size 原样返回（负值由核对层按真错误保留条目）。
//
// 卷视图不可用时返回错误（本轮不判定、条目保留）：绝不能拿别的卷的远端事实去判它。
//
// **下探 `sync.Innermost`**（与补传 `cacheRecoverStat` 同口径）：核对要的是**远端事实**，
// 装饰器的 Stat 可能合成/改写语义（`CachedFS.Stat` 对 `awaiting_upload` 就合成本地元信息）。
// 当前核对候选已排除 `awaiting_upload` 使其等价，但语义扩展后「等价」会静默失效并误删缓存
// ⇒ 结构上直取最内层。
func cacheVerifyStat(views cacheVerifyViews) cache.StatFunc {
	return func(ctx context.Context, ref cache.EntryRef) (int64, int64, error) {
		view, ok := views.VolumeView(ref.Volume, registry.ViewUser)
		if !ok || view == nil {
			return 0, 0, fmt.Errorf("cache: 核对取不到卷 %q 的视图", ref.Volume)
		}
		e, err := syncpkg.Innermost(view).Stat(ctx, ref.Path)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return 0, 0, fs.ErrNotExist
			}
			return 0, 0, err
		}
		if e == nil {
			// 空条目 ≠ 不存在（sync.FS 契约：缺失必须用 fs.ErrNotExist 表达）。外部后端对
			// 存在对象返回空条目的情形真实存在 ⇒ 按**不可判定**处理（条目保留，见 verify.go
			// 的「两轮佐证」）；把它当不存在会让核对误删有效缓存（2026-11-30 生产实测）。
			return 0, 0, fmt.Errorf("cache: 核对无法判定 %q 是否存在（后端返回空条目）", ref.Path)
		}
		return e.Size, 0, nil
	}
}
