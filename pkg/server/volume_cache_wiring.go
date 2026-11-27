// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// volume_cache_wiring.go 是「远程卷本地缓存卷」的装配接线（设计
// docs/designs/2026-11-27-remote-cache-volume.md §4.2/§5）：
//
//  1. 按 `cache_pools` 构造缓存池：`cache.Open → Rebuild → 启动后台淘汰 worker`，
//     池状态库落 `<storage_root>/meta/cache/<pool>.json`；每块 cache 盘尽力加
//     `pkg/server/filelock` 跨进程互斥（不可用时告警降级）。
//  2. 把 `capacity.SetFSDecorator` 注入**整卷唯一入口** `capacity.WrapStorageVolume`
//     （任务 9 的进程级 setter），使配置卷 / 用户卷 / secretdata / 恢复卷 4 个装配入口
//     零改动自动继承，且卷 FS 仍只取一次（R27 预算不上调）。
//  3. 生命周期：池完成 Open+Rebuild 之后才安装 decorator（`WrapStorageVolume` 在装配
//     过程中**取到 raw 就立即**调用装饰器——晚装会让本轮装配的卷漏接）；关闭时先停止
//     worker、关闭池（Flush 状态库）、释放文件锁，最后 `SetFSDecorator(nil)` 清除。
//
// 装饰语义（设计 §5.2）：
//   - 卷未声明 `extra.cache` 或 `enabled: false` ⇒ 返回 raw（纯透传，零回归）；
//   - 私密卷（`volumePrivate`：secretdata 或非直链外部卷）默认不缓存内容，
//     `extra.cache.persist_private: true` 才允许；
//   - 池的 `Volumes` 声明（`cache.Config.Volumes`，来自 `cache_pools` 与卷 `extra.cache.pool`
//     的交叉引用）是重建期条目归属的权威：池已声明卷集合但**不含**当前卷 ⇒ 不装饰
//     （否则重启重建会把 A 卷的物理文件归属给 B 卷）；空声明（用户卷专用池）允许装饰，
//     但重启后盘上条目无法归属（缓存可丢弃，不影响正确性）。
//   - 一切构造失败（池缺失/策略非法/CachedFS 参数非法）**fail-open 返回 raw**：缓存是
//     加速层，绝不因缓存问题阻断卷装配或业务读写。

package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/cocomhub/sproxy/internal/slogutil"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/filelock"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
	"github.com/cocomhub/sproxy/pkg/volume/capacity"
	"github.com/cocomhub/sproxy/pkg/volume/enclosure"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

const (
	// cacheStateDirName 是池状态库目录名（`<storage_root>/meta/cache`）。
	cacheStateDirName = "cache"
	// cacheLockFileName 是每块 cache 盘的跨进程互斥锁文件名。
	//
	// 单段文件名（不含 "/"）：池重建把「路径至少两段」的文件才当缓存条目
	// （rebuild.go 的 validRebuiltPath），因此锁文件不会被误登记为条目（只会计一次
	// skipped_invalid 诊断计数）。
	cacheLockFileName = ".sproxy-cache.lock"
)

// cacheDiskLock 是一条已获取的 cache 盘跨进程锁（pool 用于重建失败时按池回收）。
type cacheDiskLock struct {
	pool string
	f    *os.File
}

// volumeCacheInfo 是装饰决策所需的卷事实。
//
// 配置卷来自 `cfg.Volumes`；运行时用户卷来自卷集合或用户卷 store。字段是
// `volumePrivate`/`extra.cache` 判定的**最小投影**（不持有整份 volume.Volume）。
type volumeCacheInfo struct {
	typ        string
	directLink bool
	extra      map[string]any
	// enclosure 标记封装声明卷（wrapper 类型 + extra.source）：它们不承载真实字节，
	// 数据面由源卷的 FS 提供（缓存也只应装饰源卷）⇒ 装饰器直接透传。
	enclosure bool
}

// cacheWiring 持有缓存池、后台 worker、文件锁与装饰器生命周期。
//
// 并发契约：pools/workers/locks/closed/installed 由 mu 保护；volSet/uvStore 是装配期
// 一次写入、之后只读的迟绑定句柄（atomic.Pointer，避免与运行期装饰调用构成数据竞争）。
// 装饰决策的卷事实与策略缓存放 sync.Map（只增不删，卷配置在运行期不可变）。
type cacheWiring struct {
	cfg *Config
	log *slog.Logger

	mu        sync.Mutex
	pools     map[string]*cache.Pool
	workers   []*cache.EvictWorker
	locks     []cacheDiskLock
	cancel    context.CancelFunc
	closed    bool
	installed bool

	// declared 是「池名 → 该池声明的卷名集合」（装配期构造，之后只读）。
	declared map[string]map[string]struct{}
	// volList 是「池名 → 声明卷名列表」（保持 cfg 声明序，用于诊断日志/测试）。
	volList map[string][]string
	// cfgVolumes 是配置声明卷的事实（装配期构造，之后只读）。
	cfgVolumes map[string]volumeCacheInfo

	// infos 缓存运行期解析到的卷事实（用户卷 store 扫描较贵；卷配置运行期不可变）。
	infos sync.Map // map[string]volumeCacheInfo
	// policies 缓存「(池, allowPrivate) → 编译后策略」。
	policies sync.Map // map[string]*cache.Policy

	volSet  atomic.Pointer[registry.Set]
	uvStore atomic.Pointer[UserVolumeStore]
}

// buildCachePools 按 `cfg.CachePools` 构造并打开全部缓存池。
//
// 装配顺序是硬约束（设计 §4.2/任务 12）：每个池完成 `Open → Rebuild` 后才启动淘汰
// worker，且调用方必须在 `assembleVolumes` **之前** `install()` decorator。返回的 wiring
// 即使未配置任何池也可安全使用（install/decorate 均空操作）。
//
// 失败语义：
//   - 配置/IO 硬错误（池配置不符、状态库打不开、策略编译失败）⇒ 返回 error，启动 fail-fast；
//   - 单池 `Rebuild` 失败 ⇒ 记 Error 并**禁用该池**（缓存是加速层，不阻断启动）；
//   - 文件锁不可用 ⇒ 记 Warn 降级（`pkg/server/filelock` 在 Windows 恒为空操作）。
func buildCachePools(ctx context.Context, cfg *Config, storageRoot string, log *slog.Logger) (*cacheWiring, error) {
	log = slogutil.Default(log)
	w := &cacheWiring{
		cfg:        cfg,
		log:        log,
		pools:      map[string]*cache.Pool{},
		declared:   map[string]map[string]struct{}{},
		volList:    map[string][]string{},
		cfgVolumes: map[string]volumeCacheInfo{},
	}
	if cfg == nil || len(cfg.CachePools) == 0 {
		return w, nil
	}
	for i := range cfg.Volumes {
		vc := &cfg.Volumes[i]
		w.cfgVolumes[vc.Name] = volumeCacheInfo{
			typ:        vc.Type,
			directLink: vc.DirectLink,
			extra:      vc.Extra,
			enclosure:  isEnclosureDecl(vc.Type, vc.Extra),
		}
	}
	for i := range cfg.CachePools {
		name := cfg.CachePools[i].Name
		names := cfg.CachePoolVolumes(name)
		set := make(map[string]struct{}, len(names))
		for _, vol := range names {
			set[vol] = struct{}{}
		}
		w.declared[name] = set
		w.volList[name] = names
	}
	storeDir := filepath.Join(storageRoot, "meta", cacheStateDirName)
	if err := os.MkdirAll(storeDir, 0o700); err != nil {
		return nil, fmt.Errorf("创建缓存状态库目录 %q: %w", storeDir, err)
	}
	// worker 的 ctx 绑定到 wiring 自身（Close 取消），不继承装配期 ctx——后者可能在
	// 装配结束后被取消，导致 worker 静默退出。
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	w.cancel = cancel
	for i := range cfg.CachePools {
		name := cfg.CachePools[i].Name
		pool, err := w.openCachePool(runCtx, name, storeDir)
		if err != nil {
			w.closeResources()
			cancel()
			return nil, err
		}
		if pool != nil {
			w.mu.Lock()
			w.pools[name] = pool
			w.mu.Unlock()
		}
	}
	if len(w.pools) == 0 {
		// 全部池都因重建失败被禁用：没有任何缓存能力，保留 wiring（Close 幂等）即可。
		cancel()
		w.cancel = nil
	}
	return w, nil
}

// openCachePool 构造并打开单个池；返回 (nil,nil) 表示该池被禁用（Rebuild 失败）。
func (w *cacheWiring) openCachePool(ctx context.Context, name, storeDir string) (*cache.Pool, error) {
	cc, err := w.cfg.CacheConfig(name)
	if err != nil {
		return nil, fmt.Errorf("缓存池 %q 构造配置: %w", name, err)
	}
	poolCfg, ok := w.cfg.CachePoolByName(name)
	if !ok {
		return nil, fmt.Errorf("缓存池 %q 未在 cache_pools 声明", name)
	}
	policyCfg, err := poolCfg.ToPolicyConfig()
	if err != nil {
		return nil, fmt.Errorf("缓存池 %q 策略: %w", name, err)
	}
	policy, err := cache.NewPolicy(policyCfg, cache.BuiltinContext{})
	if err != nil {
		return nil, fmt.Errorf("缓存池 %q 策略非法: %w", name, err)
	}
	store, err := cache.OpenStore(filepath.Join(storeDir, name+".json"))
	if err != nil {
		return nil, fmt.Errorf("缓存池 %q 状态库: %w", name, err)
	}
	cc.Store = store
	cc.Policy = policy
	pool, err := cache.Open(cc)
	if err != nil {
		return nil, fmt.Errorf("缓存池 %q 打开: %w", name, err)
	}
	w.lockPoolDisks(name, cc.Storages)
	if err := pool.Rebuild(); err != nil {
		// 状态库落盘失败等硬错误：禁用本池（fail-open），不阻断启动。
		w.log.Error("缓存池启动重建失败，本池已禁用（缓存是加速层，不阻断启动）",
			"pool", name, "error", err)
		_ = pool.Close()
		w.unlockDisksForPool(name)
		return nil, nil
	}
	worker := pool.NewEvictWorker(cache.DefaultEvictInterval)
	worker.Start(ctx)
	w.mu.Lock()
	w.workers = append(w.workers, worker)
	w.mu.Unlock()
	w.log.Info("缓存池装配完成（Open → Rebuild → worker）",
		"pool", name, "storages", len(cc.Storages), "volumes", w.volList[name])
	return pool, nil
}

// lockPoolDisks 尽力为每块 cache 盘加跨进程文件锁（失败只告警降级，见任务 12a 义务）。
func (w *cacheWiring) lockPoolDisks(poolName string, storages []cache.Storage) {
	for _, s := range storages {
		if err := os.MkdirAll(s.Root, 0o700); err != nil {
			w.log.Warn("缓存盘目录不可创建，跳过文件锁", "pool", poolName, "root", s.Root, "error", err)
			continue
		}
		f, err := os.OpenFile(filepath.Join(s.Root, cacheLockFileName), os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			w.log.Warn("缓存锁文件不可打开，降级为无跨进程互斥", "pool", poolName, "root", s.Root, "error", err)
			continue
		}
		if err := filelock.Lock(f); err != nil {
			w.log.Warn("缓存盘文件锁获取失败，降级为无跨进程互斥", "pool", poolName, "root", s.Root, "error", err)
			_ = f.Close()
			continue
		}
		w.mu.Lock()
		w.locks = append(w.locks, cacheDiskLock{pool: poolName, f: f})
		w.mu.Unlock()
	}
}

// closeResources 回收构造失败路径上已打开的池、worker 与文件锁（Close 之外的清理口）。
func (w *cacheWiring) closeResources() {
	w.mu.Lock()
	workers := w.workers
	pools := make([]*cache.Pool, 0, len(w.pools))
	for _, p := range w.pools {
		pools = append(pools, p)
	}
	locks := w.locks
	w.workers, w.locks = nil, nil
	w.pools = map[string]*cache.Pool{}
	w.mu.Unlock()
	for _, worker := range workers {
		worker.Stop()
	}
	for _, pool := range pools {
		_ = pool.Close()
	}
	for _, l := range locks {
		_ = filelock.Unlock(l.f)
		_ = l.f.Close()
	}
}

// unlockDisksForPool 释放某池已持有的文件锁（Rebuild 失败时回收）。
func (w *cacheWiring) unlockDisksForPool(poolName string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	kept := w.locks[:0]
	for _, l := range w.locks {
		if l.pool == poolName {
			_ = filelock.Unlock(l.f)
			_ = l.f.Close()
			continue
		}
		kept = append(kept, l)
	}
	w.locks = kept
}

// install 把装饰器安装进整卷唯一入口（`capacity.SetFSDecorator`）。
//
// 调用方必须保证：所有池已完成 Open+Rebuild（buildCachePools 返回即满足），且本调用在
// `assembleVolumes` **之前**（`WrapStorageVolume` 在装配时立即应用装饰器）。未开任何池时
// 为空操作（不触碰进程级全局，零回归）。
func (w *cacheWiring) install() {
	if w == nil {
		return
	}
	w.mu.Lock()
	if w.closed || len(w.pools) == 0 {
		w.mu.Unlock()
		return
	}
	w.installed = true
	w.mu.Unlock()
	capacity.SetFSDecorator(w.decorate)
}

// Disable 清除进程级装饰器（装配失败路径；Close 也会做）。
func (w *cacheWiring) Disable() {
	if w == nil {
		return
	}
	w.mu.Lock()
	installed := w.installed
	w.installed = false
	w.mu.Unlock()
	if installed {
		capacity.SetFSDecorator(nil)
	}
}

// bindVolumeSet 迟绑定运行时卷集合（供装饰器解析运行时用户卷的 extra）。
func (w *cacheWiring) bindVolumeSet(set *registry.Set) {
	if w != nil {
		w.volSet.Store(set)
	}
}

// bindUserVolumeStore 迟绑定用户卷 store（重启恢复与运行期建卷的卷事实来源）。
func (w *cacheWiring) bindUserVolumeStore(store *UserVolumeStore) {
	if w != nil {
		w.uvStore.Store(store)
	}
}

// Close 停止 worker、关闭全部池（Flush 状态库）、释放文件锁并清除装饰器（幂等）。
func (w *cacheWiring) Close() error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil
	}
	w.closed = true
	installed := w.installed
	w.installed = false
	cancel := w.cancel
	workers := w.workers
	pools := make([]*cache.Pool, 0, len(w.pools))
	for _, p := range w.pools {
		pools = append(pools, p)
	}
	locks := w.locks
	w.cancel, w.workers, w.locks = nil, nil, nil
	w.pools = map[string]*cache.Pool{}
	w.mu.Unlock()

	if installed {
		capacity.SetFSDecorator(nil)
	}
	if cancel != nil {
		cancel()
	}
	for _, worker := range workers {
		worker.Stop()
	}
	var errs []error
	for _, pool := range pools {
		if err := pool.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	for _, l := range locks {
		_ = filelock.Unlock(l.f)
		_ = l.f.Close()
	}
	return errors.Join(errs...)
}

// poolVolumeSet 返回池声明的卷名集合（未知池返回 false）。
func (w *cacheWiring) poolVolumeSet(name string) (map[string]struct{}, bool) {
	if w == nil {
		return nil, false
	}
	set, ok := w.declared[name]
	return set, ok
}

// pool 返回已打开且未关闭的池（不存在/已关闭 ⇒ nil）。
func (w *cacheWiring) pool(name string) *cache.Pool {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	return w.pools[name]
}

// decorate 是 `capacity.FSDecorator` 的实现：按卷事实与 `extra.cache` 决定是否包装。
//
// 恒 fail-open：任何「无法确定/无法构造」的情况都返回 raw（缓存是加速层）。
func (w *cacheWiring) decorate(name string, raw syncpkg.FS) syncpkg.FS {
	if w == nil || raw == nil || w.isClosed() {
		return raw
	}
	info, ok := w.volumeInfo(name)
	// 未知卷/本地卷/封装声明卷：本地 I/O 无需缓存（设计「本地卷零拷贝」），封装卷不
	// 承载真实字节（数据面由源卷提供）。
	if !ok || info.typ == "" || info.typ == volume.TypeLocal || info.enclosure {
		return raw
	}
	if fsys, wrapped := w.decorateRemote(name, info, raw); wrapped {
		return fsys
	}
	return raw
}

// isClosed 报告 wiring 是否已关闭（关闭后装饰链不得再挂缓存）。
func (w *cacheWiring) isClosed() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.closed
}

// decorateRemote 对「已确认是远程非封装卷」执行 extra.cache 判定与装饰构造。
func (w *cacheWiring) decorateRemote(name string, info volumeCacheInfo, raw syncpkg.FS) (syncpkg.FS, bool) {
	ex, configured, err := volumeCacheExtra(name, info.extra)
	if err != nil {
		w.log.Warn("卷 extra.cache 解析失败，跳过缓存", "volume", name, "error", err)
		return nil, false
	}
	if !configured || !ex.Enabled {
		return nil, false
	}
	if !w.poolDeclaresVolume(name, ex.Pool) {
		return nil, false
	}
	return w.buildCachedFS(name, info, ex, raw)
}

// poolDeclaresVolume 校验卷与池的声明关系：池必须已声明；池有卷集合时必须含本卷。
//
// 为什么必须有「集合内不含本卷 ⇒ 不缓存」：重启重建按 `cache.Config.Volumes` 归属盘上
// 物理文件（rebuild.go 的 volumeResolver），未在集合内的卷被装饰会把**别的卷**的文件
// 当成自己的缓存命中 ⇒ 串卷读到错误内容。
func (w *cacheWiring) poolDeclaresVolume(name, poolName string) bool {
	declared, ok := w.poolVolumeSet(poolName)
	if !ok {
		w.log.Warn("卷引用了未声明的缓存池，跳过缓存", "volume", name, "pool", poolName)
		return false
	}
	if len(declared) == 0 {
		return true
	}
	if _, ok := declared[name]; ok {
		return true
	}
	w.log.Warn("卷不在缓存池的声明卷列表内，跳过缓存（防重启重建归属错卷）",
		"volume", name, "pool", poolName)
	return false
}

// buildCachedFS 构造缓存装饰器：私密卷门控 → 取池 → 构造策略 → 包装。
func (w *cacheWiring) buildCachedFS(name string, info volumeCacheInfo, ex config.VolumeCacheExtra, raw syncpkg.FS) (syncpkg.FS, bool) {
	private := volumeTypePrivate(info.typ, info.directLink)
	if private && !ex.PersistPrivate {
		return nil, false // 私密卷默认不落明文缓存（安全默认）
	}
	pool := w.pool(ex.Pool)
	if pool == nil {
		w.log.Warn("缓存池未就绪（重建失败/已关闭），跳过缓存", "volume", name, "pool", ex.Pool)
		return nil, false
	}
	policy, err := w.policyFor(ex.Pool, ex.PersistPrivate)
	if err != nil {
		w.log.Warn("缓存策略不可用，跳过缓存", "volume", name, "pool", ex.Pool, "error", err)
		return nil, false
	}
	cfs, err := cache.NewCachedFS(raw, pool, cache.FSOptions{
		Volume: name,
		Policy: policy,
		Entry:  cache.EntryContext{Private: private},
	})
	if err != nil {
		w.log.Warn("缓存装饰器构造失败，跳过缓存", "volume", name, "error", err)
		return nil, false
	}
	return cfs, true
}

// volumeInfo 解析卷事实：配置卷（装配期即用）→ 运行时卷集合 → 用户卷 store。
func (w *cacheWiring) volumeInfo(name string) (volumeCacheInfo, bool) {
	if v, ok := w.infos.Load(name); ok {
		info, ok := v.(volumeCacheInfo)
		return info, ok
	}
	if v, ok := w.cfgVolumes[name]; ok {
		return v, true
	}
	if set := w.volSet.Load(); set != nil {
		if v, ok := set.ByName(name); ok {
			info := volumeCacheInfo{
				typ:        v.Type,
				directLink: v.DirectLink,
				extra:      v.Extra,
				enclosure:  enclosure.IsDeclared(v),
			}
			w.infos.Store(name, info)
			return info, true
		}
	}
	if store := w.uvStore.Load(); store != nil {
		if info, ok := w.userVolumeInfoFromStore(store, name); ok {
			w.infos.Store(name, info)
			return info, true
		}
	}
	return volumeCacheInfo{}, false
}

// userVolumeInfoFromStore 用用户卷 store 的**本地卷名索引**解析卷事实。
//
// 索引缺失（store 未装配索引文件/首次运行）时**放弃缓存**而不是退化为全量扫描：
// `volumeInfo` 在请求热路径上被调用（首个请求触发），扫描全部 owner 的目录读文件是
// O(卷数) 的 IO 放大。缓存是加速层 ⇒ fail-open（宁可不加速）。
func (w *cacheWiring) userVolumeInfoFromStore(store *UserVolumeStore, name string) (volumeCacheInfo, bool) {
	uv, ok := store.IndexedVolume(name)
	if !ok || uv == nil {
		return volumeCacheInfo{}, false
	}
	// UserVolume 不持久化 DirectLink（volumeFromUserVolume 亦不设置）⇒ 恒按非直链
	// （私密）处理，与恢复路径的 volumePrivate 判定一致。
	return volumeCacheInfo{typ: uv.Type, extra: uv.Extra}, true
}

// noteVolume 登记一个运行期新增卷的缓存事实（建卷路径在 WrapStorageVolume 之前调用）。
//
// 为什么需要显式登记：运行期建卷时 `capacity.WrapStorageVolume` 早于 store 落盘与
// `Set` 注册 ⇒ 装饰器此刻既查不到卷集合也查不到 store；不登记会让新卷在**本进程内**
// 到重启前都不缓存（配置了 `extra.cache` 却无声不生效）。
func (w *cacheWiring) noteVolume(v volume.Volume) {
	if w == nil {
		return
	}
	w.infos.Store(v.Name, volumeCacheInfo{
		typ:        v.Type,
		directLink: v.DirectLink,
		extra:      v.Extra,
		enclosure:  enclosure.IsDeclared(v),
	})
}

// policyFor 构造（并缓存）某池的逐卷策略：`persist_private` 决定内置规则是否允许私密卷。
func (w *cacheWiring) policyFor(poolName string, allowPrivate bool) (*cache.Policy, error) {
	key := poolName + "\x00" + boolKey(allowPrivate)
	if v, ok := w.policies.Load(key); ok {
		if policy, ok := v.(*cache.Policy); ok {
			return policy, nil
		}
	}
	pcfg, ok := w.cfg.CachePoolByName(poolName)
	if !ok {
		return nil, fmt.Errorf("缓存池 %q 未声明", poolName)
	}
	pc, err := pcfg.ToPolicyConfig()
	if err != nil {
		return nil, err
	}
	policy, err := cache.NewPolicy(pc, cache.BuiltinContext{AllowPrivate: allowPrivate})
	if err != nil {
		return nil, err
	}
	w.policies.Store(key, policy)
	return policy, nil
}

// volumeCacheExtra 解析卷 `extra.cache`（复用 config 包的唯一解析/类型校验实现）。
func volumeCacheExtra(name string, extra map[string]any) (config.VolumeCacheExtra, bool, error) {
	return VolumeConfig{Name: name, Extra: extra}.CacheExtra()
}

// boolKey 把布尔值渲染为策略缓存键片段。
func boolKey(b bool) string {
	if b {
		return "1"
	}
	return "0"
}
