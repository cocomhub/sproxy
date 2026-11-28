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
	"io/fs"
	"sort"
	"sync"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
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
// 供装配层在构造启动恢复入口（local_only 补传）时取同一视图句柄：补传的 Stat 与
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
		pool := w.pool(t.pool)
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
	_, free, _, err := diskStats(ctx, root, w.log)
	if err != nil {
		return 0, err
	}
	return free, nil
}

// startVerify 按池 `ttl_verify`/`verify_budget` 启动新鲜度核对 worker（幂等）。
//
// 卷路由约束（**为什么只对「实际被装饰的单卷池」启动**）：`cache.StatFunc` 只接收
// `(ctx, rel)`——远端相对路径不含卷名，多卷共池 / 用户卷共池时无法判定该 Stat 属于哪个卷。
// 把 rel 猜给任一卷会把 A 卷的大小当成 B 卷的事实 ⇒ 误删缓存。
//
// 判据用 **`liveCFS`（实际被装饰的卷）**而不是 `volList`（声明集合）：声明了但未装饰的卷
// （私密卷未 persist_private、池被禁用等）没有缓存条目，把它们计入会让同池的另一个可缓存
// 卷被误判为「多卷」而永不核对。运行期新建/恢复的用户卷在装饰登记时经
// `tryStartVerifyVolume` 再次尝试（`declared==0` 的用户卷专用池因此也能收敛）。
func (w *cacheWiring) startVerify(views cacheVerifyViews) {
	if w == nil || views == nil {
		return
	}
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return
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
	ex, ok := w.cacheBaseline(name)
	if !ok {
		return
	}
	w.reconcileVerifyPool(ex.Pool, views)
}

// reconcileVerifyPool 按池**重估**核对接线（唯一判定入口，幂等、按池串行）。
//
// 判定必须与「worker 是否已运行」无关地先看当前实际被装饰卷集合：
//   - 0 卷：无可核对对象（已运行则停掉，避免 worker 持着已被移除卷的 FS 视图空转）；
//   - 1 卷：该卷就是唯一远端 → 启动（已运行且卷未变则空操作）；
//   - >1 卷：StatFunc 无卷维度，无法路由 ⇒ **停掉已运行的 worker** 并一次性告警
//     （继续跑会把 B 卷的 rel 打到 A 的后端，ErrNotExist 会误删 B 的缓存条目）。
//
// 为什么必须「先判多卷、再判是否已运行」：晚加入同池的卷（用户卷专用池 declared==0 +
// 运行期/恢复新建）不会重新过装配期，只有本函数在装饰登记/卷删除时重估才能拦住它。
//
// **按池互斥（审查 TOCTOU）**：`快照 → 决策 → Start/Stop → 登记` 全在同一把 per-pool 锁内。
// 否则两次并发重估会各自看到旧快照（一个看到 1 卷启动、另一个看到 2 卷却因「已登记」早退）
// 或互相把对方刚启动的 worker 停掉。锁序：poolVerifyMu → w.mu（持有验证锁时仍可安全取
// 卷事实/登记，`cacheBaseline`/`decoratedVolumesForPool` 内部再取 w.mu 不构成反向）。
func (w *cacheWiring) reconcileVerifyPool(poolName string, views cacheVerifyViews) {
	if w == nil || views == nil {
		return
	}
	pool := w.pool(poolName)
	if pool == nil {
		return
	}
	mu := w.verifyPoolLock(poolName)
	mu.Lock()
	defer mu.Unlock()
	vols := w.decoratedVolumesForPool(poolName)
	if len(vols) > 1 {
		if w.unregisterVerifyPool(poolName) {
			pool.StopVerify()
		}
		w.warnVerifyOnce("multi:"+poolName,
			"缓存池有多个实际被装饰卷，新鲜度核对已停止（StatFunc 无卷维度，继续核对会误删其它卷的缓存条目）",
			"pool", poolName, "volumes", vols)
		return
	}
	if len(vols) == 0 {
		if w.unregisterVerifyPool(poolName) {
			pool.StopVerify()
		}
		return
	}
	// 单卷：仅当「已运行的 worker 正好绑定的就是该卷」才保留；绑定卷已删除/同名重建换了
	// FS 视图（旧 worker 持旧视图 Stat 新卷路径会误删条目）⇒ 停旧启新。
	if bound, running, ok := w.verifyBinding(poolName); running {
		if ok && bound == vols[0] {
			return
		}
		w.unregisterVerifyPool(poolName)
		pool.StopVerify()
	}
	view, ok := views.VolumeView(vols[0], registry.ViewUser)
	if !ok || view == nil {
		w.log.Warn("卷视图不可用，新鲜度核对不启动", "pool", poolName, "volume", vols[0])
		return
	}
	interval, budget := w.verifySchedule(poolName)
	pool.StartVerify(context.Background(), interval, budget, cacheVerifyStat(view))
	w.registerVerifyPool(poolName, pool, vols[0])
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
		if ex, ok := w.cacheBaseline(name); ok && ex.Pool == poolName {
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
// 契约（与 cache.StatFunc 对齐）：
//   - 远端不存在（Stat 返回 nil）⇒ `fs.ErrNotExist`（其他错误原样返回 ⇒ 条目保留）；
//   - mtime 恒返回 0：后端普遍不提供**稳定** mtime（有的按请求时间生成），把抖动值当
//     基线会让条目被反复判陈旧并删除（任务 11.5 审查 I-2）；
//   - size 原样返回（负值由核对层按真错误保留条目）。
//
// **下探 `sync.Innermost`**（与补传 `cacheRecoverStat` 同口径）：核对要的是**远端事实**，
// 装饰器的 Stat 可能合成/改写语义（`CachedFS.Stat` 对 `local_only` 就合成本地元信息）。
// 当前核对候选已排除 `local_only` 使其等价，但语义扩展后「等价」会静默失效并误删缓存
// ⇒ 结构上直取最内层。
func cacheVerifyStat(view syncpkg.FS) cache.StatFunc {
	return func(ctx context.Context, rel string) (int64, int64, error) {
		e, err := syncpkg.Innermost(view).Stat(ctx, rel)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return 0, 0, fs.ErrNotExist
			}
			return 0, 0, err
		}
		if e == nil {
			return 0, 0, fs.ErrNotExist
		}
		return e.Size, 0, nil
	}
}
