// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumestate

import (
	"container/list"
	"context"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// DefaultTTL 是卷状态缓存的默认有效期：**0 = 永不过期**（用户裁定 2026-10-29）。
//
// 语义：缓存是**正常路径**——本进程的写由事件写穿（下一次读立即可见）。**进程外**改动
// （运维直写盘、同根多实例、备份恢复）**不会**被自动感知：既不按时间过期、也不鼓励用短
// TTL 去「猜」收敛窗口，需要可见时**显式刷新**（`POST /api/volumes/refresh?volume=<卷>`）；
// 卷若实现 `volume.StateGeneration`，代际变化仍会触发回源（唯一非显式收敛路径）。
//
// 需要时间兜底的部署可显式配置 `volume_state.ttl: 5m`；`volume_state.ttl: -1` 表示
// **每次回源**（调试/强一致）。
const DefaultTTL = 0

// DefaultMaxEntries 是内存 LRU 的默认容量（目录快照**数**）。
const DefaultMaxEntries = 4096

// DefaultMaxTotalEntries 是内存缓存的**总条目预算**（所有目录快照的 entries 之和）。
// 单看目录数不足以约束内存：一个 10 万文件的目录就占 10 万条。超预算按 LRU 淘汰；
// 单目录快照本身超过预算 ⇒ **不缓存**（回源，避免单条巨型条目挤占全部预算）。
const DefaultMaxTotalEntries = 200_000

// Options 是 Cache 的构造参数（全部有安全默认：零值可用）。
type Options struct {
	// TTL 按卷名返回缓存有效期：**0 = 永不过期（默认）**，仅写穿/显式 refresh/代际变化
	// 才会更新；>0 按时间过期（可选的兜底）；<0 = 该卷禁用缓存（每次回源，调试/强一致）。
	TTL func(volume string) time.Duration
	// MaxEntries 内存 LRU 容量（目录快照数；<=0 ⇒ DefaultMaxEntries）。
	MaxEntries int
	// MaxTotalEntries 总条目预算（所有目录 entries 之和；<=0 ⇒ DefaultMaxTotalEntries）。
	MaxTotalEntries int
	// Store 落盘区（nil 或未启用 ⇒ 仅内存）。
	Store *Store
	// Persist 按卷名返回**是否允许落盘**（保密卷默认 false：只落内存，避免元数据明文落节点磁盘）。
	// nil ⇒ 全部允许（调用方已按卷类型决定是否启用本层）。
	Persist func(volume string) bool
	// Now 时钟（测试注入；nil ⇒ time.Now）。
	Now func() time.Time
	// Log 日志（nil ⇒ slog.Default）。
	Log *slog.Logger
}

// Cache 是卷状态的**唯一缓存实现**（P1 卷维度：键 = 卷名 + FS 相对路径）。
//
// 并发：整体单锁（含 LRU 与落盘路径计算）。命中路径只有一次 map 查找 + 新鲜度判定，
// 无 I/O ⇒ 锁内耗时可控；回源在锁外执行（避免慢远端阻塞其它卷）。
type Cache struct {
	mu sync.Mutex
	// hits/misses 是可观测计数（`/metrics`；审计 2026-10-29 P2-5）：命中率是判断「缓存是否
	// 真正生效 / 是否被进程外改动打穿」的唯一现场证据。
	hits   atomic.Int64
	misses atomic.Int64
	// sidecarReads/sidecarErrors：本地卷列举时「读 sidecar 补 checksum」的尝试数与失败数
	// （可观测面；用于评估并发批量读的收益与 sidecar 缺失率）。
	sidecarReads  atomic.Int64
	sidecarErrors atomic.Int64
	lru           *list.List               // 元素为 *cacheEntry；Front = 最近使用
	items         map[string]*list.Element // key = volume + "\x00" + fsPath
	maxItems      int
	// totalEntries 是当前所有快照 entries 之和（内存占用上界的计量口径）。
	totalEntries    int
	maxTotalEntries int
	opts            Options
	log             *slog.Logger
}

// cacheEntry 是 LRU 元素。
type cacheEntry struct {
	key  string
	vol  string
	path string
	snap *DirSnapshot
}

// New 构造缓存。
func New(opts Options) *Cache {
	if opts.MaxEntries <= 0 {
		opts.MaxEntries = DefaultMaxEntries
	}
	if opts.MaxTotalEntries <= 0 {
		opts.MaxTotalEntries = DefaultMaxTotalEntries
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	log := opts.Log
	if log == nil {
		log = slog.Default()
	}
	return &Cache{
		lru:             list.New(),
		items:           make(map[string]*list.Element, opts.MaxEntries),
		maxItems:        opts.MaxEntries,
		maxTotalEntries: opts.MaxTotalEntries,
		opts:            opts,
		log:             log,
	}
}

// cacheKey 拼接缓存键（分隔符用 NUL：卷名与路径都不含 NUL ⇒ 无歧义）。
func cacheKey(vol, fsPath string) string { return vol + "\x00" + fsPath }

// ttlFor 返回该卷的 TTL 策略（未注入 ⇒ DefaultTTL）。
func (c *Cache) ttlFor(vol string) time.Duration {
	if c.opts.TTL == nil {
		return DefaultTTL
	}
	return c.opts.TTL(vol)
}

// Get 返回目录的直接子项：命中且新鲜 ⇒ 缓存；否则回源并写回。
//
// probe 是**廉价代际探测**（卷实现 StateGeneration 时由装饰器提供；未实现 ⇒ nil）：
// 命中前比对代际，变化即回源——这是「跨进程/外部改动」的收敛路径。
// fetch 是回源函数（由装饰器给出，通常为 inner.ListDir）。
//
// A 类安全口径：本方法只服务**结构视图（list）**；需要 checksum 做安全判定的调用方
// 必须走「现取 Stat / FileMeta」而不是信任缓存条目（见包文档）。
func (c *Cache) Get(
	ctx context.Context,
	vol, fsPath string,
	probe func(context.Context, string) (uint64, bool),
	fetch func(context.Context) ([]syncpkg.Entry, error),
) ([]syncpkg.Entry, error) {
	fsPath = normalizePath(fsPath)
	if c.ttlFor(vol) < 0 { // 禁用缓存
		return fetch(ctx)
	}
	key := cacheKey(vol, fsPath)
	if snap, ok := c.lookupFresh(ctx, key, vol, fsPath, probe); ok {
		c.hits.Add(1)
		return snap.Entries, nil
	}
	c.misses.Add(1)
	entries, err := fetch(ctx)
	if err != nil {
		return nil, err
	}
	var gen uint64
	if probe != nil {
		if g, ok := probe(ctx, fsPath); ok {
			gen = g
		}
	}
	c.store(vol, fsPath, &DirSnapshot{
		Entries:   entries,
		Gen:       gen,
		FetchedAt: c.opts.Now().UnixNano(),
		Volume:    vol,
	})
	return entries, nil
}

// lookupFresh 命中判定：内存 → 磁盘 → TTL → 代际。
func (c *Cache) lookupFresh(
	ctx context.Context, key, vol, fsPath string,
	probe func(context.Context, string) (uint64, bool),
) (*DirSnapshot, bool) {
	snap, elem := c.lookupOrLoadDisk(key, vol, fsPath)
	if snap == nil {
		return nil, false
	}
	if !c.freshByTTL(vol, snap) || !c.freshByGen(ctx, fsPath, snap, probe) {
		c.drop(key, elem)
		return nil, false
	}
	c.moveFront(elem)
	return snap, true
}

// lookupOrLoadDisk 内存命中；否则尝试磁盘快照（重启后免全量远端往返）。
func (c *Cache) lookupOrLoadDisk(key, vol, fsPath string) (*DirSnapshot, *list.Element) {
	if snap, elem := c.lookup(key); snap != nil {
		return snap, elem
	}
	if c.opts.Store == nil || !c.persistAllowed(vol) {
		return nil, nil
	}
	d, ok := c.opts.Store.Load(vol, fsPath)
	if !ok || d.Volume != vol {
		return nil, nil
	}
	return d, c.pushFront(key, vol, fsPath, d)
}

// freshByTTL 判定时间新鲜度（TTL<=0 ⇒ 不按时间过期）。
func (c *Cache) freshByTTL(vol string, snap *DirSnapshot) bool {
	ttl := c.ttlFor(vol)
	if ttl <= 0 {
		return true
	}
	return c.opts.Now().UnixNano()-snap.FetchedAt <= int64(ttl)
}

// freshByGen 判定代际新鲜度：探测失败或不一致 ⇒ 不新鲜（回源取真值，绝不乐观复用）。
func (c *Cache) freshByGen(ctx context.Context, fsPath string, snap *DirSnapshot, probe func(context.Context, string) (uint64, bool)) bool {
	if probe == nil {
		return true
	}
	gen, ok := probe(ctx, fsPath)
	return ok && gen == snap.Gen
}

// lookup 取内存快照（不判定新鲜度）。
func (c *Cache) lookup(key string) (*DirSnapshot, *list.Element) {
	c.mu.Lock()
	defer c.mu.Unlock()
	elem, ok := c.items[key]
	if !ok {
		return nil, nil
	}
	ce, _ := elem.Value.(*cacheEntry)
	if ce == nil {
		return nil, nil
	}
	return ce.snap, elem
}

// store 写回内存 LRU + 落盘（best-effort）。
func (c *Cache) store(vol, fsPath string, snap *DirSnapshot) {
	key := cacheKey(vol, fsPath)
	c.mu.Lock()
	c.putLocked(key, vol, fsPath, snap)
	c.mu.Unlock()
	if c.opts.Store != nil && c.persistAllowed(vol) {
		c.opts.Store.Save(vol, fsPath, snap)
	}
}

// persistAllowed 报告该卷是否允许落盘（保密卷默认不允许）。
func (c *Cache) persistAllowed(vol string) bool {
	if c.opts.Persist == nil {
		return true
	}
	return c.opts.Persist(vol)
}

// pushFront 插入并返回元素（lookupFresh 从磁盘载入时用）。
func (c *Cache) pushFront(key, vol, fsPath string, snap *DirSnapshot) *list.Element {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.putLocked(key, vol, fsPath, snap)
}

// putLocked 插入/更新快照并维护 totalEntries —— **唯一记账点**（store 与 pushFront 共用，
// 避免两处各写一份导致计量漂移）。返回元素；单目录快照超总预算 ⇒ 不入场并丢弃旧快照
// （返回 nil：淘汰循环也放不下，且单条巨型条目会挤占全部预算）。调用方持锁。
func (c *Cache) putLocked(key, vol, fsPath string, snap *DirSnapshot) *list.Element {
	size := len(snap.Entries)
	if size > c.maxTotalEntries {
		c.removeElemLocked(c.items[key])
		return nil
	}
	if elem, ok := c.items[key]; ok {
		if ce, _ := elem.Value.(*cacheEntry); ce != nil {
			c.totalEntries += size - len(ce.snap.Entries)
			ce.snap = snap
		}
		c.lru.MoveToFront(elem)
		c.evictLocked()
		return elem
	}
	elem := c.lru.PushFront(&cacheEntry{key: key, vol: vol, path: fsPath, snap: snap})
	c.items[key] = elem
	c.totalEntries += size
	c.evictLocked()
	return elem
}

// removeElemLocked 摘除元素并同步 items/totalEntries（调用方持锁；nil 安全）。
func (c *Cache) removeElemLocked(elem *list.Element) {
	if elem == nil {
		return
	}
	c.lru.Remove(elem)
	if ce, _ := elem.Value.(*cacheEntry); ce != nil {
		delete(c.items, ce.key)
		c.totalEntries -= len(ce.snap.Entries)
	}
}

// evictLocked 超容淘汰（调用方持锁）：目录数 + **总条目预算** 双上限。
func (c *Cache) evictLocked() {
	for c.lru.Len() > c.maxItems || c.totalEntries > c.maxTotalEntries {
		back := c.lru.Back()
		if back == nil {
			return
		}
		c.removeElemLocked(back)
	}
}

// moveFront 提升热度（可能为 nil：磁盘载入路径已 pushFront）。
func (c *Cache) moveFront(elem *list.Element) {
	if elem == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lru.MoveToFront(elem)
}

// drop 删除某键（内存 + 落盘）。
func (c *Cache) drop(key string, elem *list.Element) {
	var vol, p string
	c.mu.Lock()
	if elem == nil {
		elem = c.items[key]
	}
	if elem != nil {
		if ce, _ := elem.Value.(*cacheEntry); ce != nil {
			vol, p = ce.vol, ce.path
		}
		c.removeElemLocked(elem)
	}
	c.mu.Unlock()
	if c.opts.Store != nil && vol != "" {
		c.opts.Store.Remove(vol, p)
	}
}

// Invalidate 是**唯一失效入口**（P3：由装饰器在写成功后自动调用，调用方无需登记）。
//
// 语义：删除该 ref 的目录快照 + 把全部祖先目录标记 stale（删除快照 ⇒ 下次读回源）。
// 内存失效不可能失败（同进程）；磁盘文件删除为 best-effort（陈旧快照另有 TTL/代际兜底）。
func (c *Cache) Invalidate(ref ObjectRef) {
	if ref.Volume == "" {
		return
	}
	p := normalizePath(ref.Path)
	prefix := p + "/"

	// 两阶段：先在同一把锁内收集"自身 + 后代"的 key，出锁后逐个 drop（drop 自己会加锁）。
	// 后代必须一起失效：删除/移动**目录树**时（Volume 后端递归删、Rename 整棵子树），
	// 被删目录的子目录快照若不失效，`GET /api/files?subdir=<已删子目录>` 会读回幽灵条目
	// （2026-12 实测：祖先冒泡只解决「父目录看见新条目」，解决不了「后代返回已删内容」）。
	c.mu.Lock()
	victims := make([]string, 0, 4)
	for key, elem := range c.items {
		ce, _ := elem.Value.(*cacheEntry)
		if ce == nil || ce.vol != ref.Volume {
			continue
		}
		cp := normalizePath(ce.path)
		if cp == p || strings.HasPrefix(cp, prefix) {
			victims = append(victims, key)
		}
	}
	c.mu.Unlock()
	for _, key := range victims {
		c.drop(key, nil)
	}

	// 再把全部祖先标记 stale（下一次读该目录时回源）。
	for _, a := range ancestorPaths(p) {
		c.drop(cacheKey(ref.Volume, a), nil)
	}

	// 磁盘侧必须**独立**清理：`drop` 只对内存命中的键生效，收集不到「只存在于磁盘」的快照
	// （已被内存 LRU 淘汰，或进程重启后内存为空）——而默认 TTL=0 永不过期，残留的落盘快照
	// 会在下次读时从磁盘复活为**幽灵视图**。两类分别对照内存口径处理：
	//   - 自身 + 后代：整树删除（后代快照散落在磁盘子树里）；
	//   - 祖先：只删各自目录的**单份**快照（其子树里还有其它目录的有效快照，不可误删）。
	if c.opts.Store != nil {
		c.opts.Store.RemoveTree(ref.Volume, p)
		for _, a := range ancestorPaths(p) {
			c.opts.Store.Remove(ref.Volume, a)
		}
	}
}

// Refresh 丢弃该卷的全部缓存（显式重建入口，对应 POST /api/volumes/refresh）。
func (c *Cache) Refresh(_ context.Context, vol string) error {
	c.mu.Lock()
	var dropped []string
	for _, elem := range c.items {
		ce, _ := elem.Value.(*cacheEntry)
		if ce != nil && ce.vol == vol {
			dropped = append(dropped, ce.path)
			c.removeElemLocked(elem)
		}
	}
	c.mu.Unlock()
	if c.opts.Store != nil {
		c.opts.Store.RemoveVolume(vol)
	}
	if len(dropped) > 0 {
		c.log.Debug("卷状态缓存已清空", "volume", vol, "dirs", len(dropped))
	}
	return nil
}

// RefreshAll 丢弃**全部卷**的缓存（显式重建入口，对应 `POST /api/volumes/refresh` 无 volume
// 形态，以及 `sclient volume refresh` 无参调用）。落盘快照同步清空——否则「永不过期」策略下
// 重启会复用旧快照，刷新等于没刷。
func (c *Cache) RefreshAll(_ context.Context) error {
	c.mu.Lock()
	dropped := c.lru.Len()
	c.lru.Init()
	c.items = make(map[string]*list.Element, c.maxItems)
	// 直接清空 LRU 绕过了 removeElemLocked ⇒ 必须显式归零计量，否则 totalEntries 残留为
	// 「幽灵占用」：evictLocked 按 totalEntries 判预算，可用容量被永久压缩（且永不收敛）。
	c.totalEntries = 0
	c.mu.Unlock()
	if c.opts.Store != nil {
		c.opts.Store.RemoveAll()
	}
	if dropped > 0 {
		c.log.Debug("卷状态缓存已全部清空", "dirs", dropped)
	}
	return nil
}

// Stats 返回缓存可观测计数：命中/未命中（回源）与当前内存条目数。
func (c *Cache) Stats() (hits, misses int64, entries int) {
	if c == nil {
		return 0, 0, 0
	}
	c.mu.Lock()
	entries = c.lru.Len()
	c.mu.Unlock()
	return c.hits.Load(), c.misses.Load(), entries
}

// SidecarStats 返回「本地卷列举读 sidecar」的计数（尝试 / 失败）；nil ⇒ (0,0)。
func (c *Cache) SidecarStats() (reads, errs int64) {
	if c == nil {
		return 0, 0
	}
	return c.sidecarReads.Load(), c.sidecarErrors.Load()
}

// Len 返回当前内存快照数（测试/指标用）。
func (c *Cache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lru.Len()
}
