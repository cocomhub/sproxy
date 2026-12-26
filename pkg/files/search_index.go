// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// search_index.go 是「搜索/列表走增量文件索引」的实现（roadmap P0 文件服务）。
//
// 动机：旧实现 Search() 每次请求 filepath.WalkDir 全量扫描 owner 的 user 桶（O(N) 且
// 大量 stat 系统调用），大文件库下搜索与列表性能随文件数线性退化。本文件引入按 owner
// 维度的内存索引：
//
//   - **首次使用全量构建**：进程内某 owner 首次搜索/列表时 WalkDir 一次构建（跳过
//     分块在途临时文件），此后只维护增量；
//   - **写路径增量维护**：upload / 分块 complete / rename / delete / rmdir 成功路径
//     upsert/rename/remove，与 checksum 台账同生命周期；
//   - **索引丢失/损坏可重建**：装配层旁路写（版本恢复）经 `InvalidateIndex(owner)`
//     显式失效，下次访问全量重建；进程重启后天然重建。
//
// 语义保持与旧实现**逐字一致**：子串匹配不区分大小写，只匹配目录/文件**名**（base name）
// 不匹配完整路径；命中目录返回 IsDir 目录条目（name = 相对 user 桶路径，跨卷去重不绑卷）；
// 命中文件 name = 完整相对路径（如 sub/keep_me.txt）；在途临时文件不参与。

import (
	"container/list"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"path"

	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// defaultMaxIndexOwners 是内存索引的 LRU 容量（owner 数上限）。每 owner 一份全量 map +
// contentTokens，多租户大库必须设上限；被淘汰者下次访问按需重建（磁盘快照仍在）。
const defaultMaxIndexOwners = 128

// indexEntry 是索引中的单个条目。Key = 相对 user 桶的完整 rel（如 "sub/keep_me.txt"），
// 不含 "user/" 前缀（与 checksum 台账的 "user/"+rel 键、以及旧搜索结果的 name 字段形态
// 分开：name 字段 = 相对 user 桶的完整 rel，ToSlash）。
type indexEntry struct {
	// name 是相对 user 桶的完整 rel（ToSlash），搜索结果的 Name 字段直接取它。
	name string
	// base 是最后一段文件名（目录/文件的本名），子串匹配只对它做。
	base string
	// isDir 表示目录条目（旧语义：目录只列一次、不绑卷、无 size/mtime/checksum）。
	isDir bool
	// size 是文件字节数（目录为 0）。
	size int64
	// modTime 是文件 UnixNano mtime（目录为 0）。
	modTime int64
	// volume 是文件所在卷名（目录为空；多卷聚合语义）。
	volume string
	// contentTokens 是内容索引（roadmap P2 内容索引残余）：从文本文件
	// 首 4KiB 抽样抽取的小写词元（字母数字段）。空 = 未启用内容索引或
	// 非文本文件。search 命中这些词元也返回该文件。
	contentTokens []string
	// tags 是文件标签（roadmap 11.10-④）：由 POST /api/tags 打标，持久化在
	// <tenant meta>/tags/<sha256(rel)>.json（tagsStore），全量构建/写路径增量
	// 时合并进条目。search?tag= 精确匹配。空 = 未打标。
	tags []string
}

// ownerIndex 是一个 owner 的索引快照。同一 owner 的所有卷并入一张表
// （rel 在 owner 逻辑树内唯一——AD-4），volume 字段记录条目物理归属。
type ownerIndex struct {
	entries map[string]*indexEntry // key = 相对 user 桶的完整 rel
}

// searchIndex 是按 owner 分片的内存索引（进程内缓存）。
//
// 并发模型：ownerIndex 在构建/失效后**整体替换**（atomic.Pointer 语义），写路径增量
// upsert/remove 在持锁下修改 map 后替换指针；读路径只读指针（无锁）。这使搜索与写路径
// 并发安全且不互相阻塞（搜索是高频读，写是低频改）。
type searchIndex struct {
	// svc 是所属 Service（标签读取走 tagsFor：meta 优先、回落 .tags）。
	// 索引只是缓存，标签的权威读取语义集中在 Service 一处。
	svc     *Service
	mu      sync.Mutex
	owners  map[string]*ownerIndex
	built   map[string]bool // owner → 是否已全量构建（防重复 WalkDir；失效后重置）
	logger  func() *slog.Logger
	volSet  func() VolumeSet
	tenant  func(volName, owner string) *storage.Tenant
	tenant0 func(owner string) *storage.Tenant
	// content 是内容索引开关（默认 false 零回归）：构建时抽样文本抽取词元。
	content bool
	// persist 是索引快照的 StateStore 适配（statestore.md §5.1 P1；nil = 本地 JSON 落盘
	// 零回归）。装配层经 AttachIndexPersist 注入（state_index.go）。
	persist *stateBackedIndexStore
	// 集群同步（roadmap 11.11 方案 A-④）：sync nil = 单节点零回归。
	sync  IndexSync
	dirty map[string]bool // 写路径增量置脏（集群 Publish 用；周期统一发布）
	// pendingSave 是「写后待落盘」标记（与 dirty 分离：保存成功即清，集群发布失败需保留重试）。
	// 由写路径增量置位、`SaveDirtyIndexSnapshots` 消费 ⇒ 崩溃窗口从「周期 interval（5m）」
	// 缩到「debounce（1s）」（审计 2026-10-29）。
	pendingSave map[string]bool
	// gen 是 per-owner 失效代际（`InvalidateIndex` 递增）：快照载入必须代际匹配，否则重建
	// ⇒ 删除快照失败（权限/占用/崩溃窗口）时失效仍然生效。全局失效（invalidateAll）
	// 由「删除全部快照」实现（含内存未知的 owner），跨进程同样有效。
	gen map[string]uint64
	// snapshotStale 记录「索引未载入期间发生过写路径变更」的 owner：其持久化快照必然过期
	// （upsert/remove 在未构建时 no-op），ensureOwner 不得直接载入旧快照，必须全量重建。
	// 为什么需要：写路径与 event bridge 之间有 ~100ms 失效延迟，新写入后立即 search 会命中
	// 旧快照（实测 lmat 矩阵：刚上传的嵌套文件搜不到）。
	snapshotStale map[string]bool
	// maxOwners/ownerOrder/ownerElems 是 owner 维度 LRU（审计 2026-10-29 P2-2）：
	// 只保留最近使用的 N 个 owner 的内存索引，超出淘汰最旧（快照保留 ⇒ 重建不打磁盘全扫）。
	maxOwners  int
	ownerOrder *list.List
	ownerElems map[string]*list.Element
	// rebuilds 是全量构建次数（可观测：`/metrics`；审计 2026-10-29 P2-5）。
	rebuilds   atomic.Uint64
	applied    appliedRev       // 副本已应用 rev（防乱序覆盖）
	revCounter map[string]int64 // 主节点 per-owner rev（启动置 1）
	nodeIDFn   func() string    // 发布者标识（装配层注入）
}

// newSearchIndex 构造索引容器。logger/volSet/tenant/tenant0 是 Service 侧能力的注入
// （构建/失效时按当前装配状态取值，避免索引持有过期引用）。
func newSearchIndex(svc *Service, logger func() *slog.Logger, volSet func() VolumeSet,
	tenant func(volName, owner string) *storage.Tenant, tenant0 func(owner string) *storage.Tenant,
	content bool) *searchIndex {
	return &searchIndex{
		svc:           svc,
		owners:        map[string]*ownerIndex{},
		built:         map[string]bool{},
		logger:        logger,
		volSet:        volSet,
		tenant:        tenant,
		tenant0:       tenant0,
		content:       content,
		pendingSave:   map[string]bool{},
		gen:           map[string]uint64{},
		snapshotStale: map[string]bool{},
		maxOwners:     defaultMaxIndexOwners,
		ownerOrder:    list.New(),
		ownerElems:    map[string]*list.Element{},
		applied:       appliedRev{rev: map[string]int64{}},
		revCounter:    map[string]int64{},
	}
}

// ensureOwner 返回 owner 的索引快照，首次访问时优先载入持久化快照（免全量
// WalkDir——roadmap 2.3 P0 持久化增强）；无快照则全量构建并落盘。
// owner 租户不可用（非法/根不可用）时返回 nil（调用方按空结果处理，与旧语义一致）。
// persist 非 nil（StateStore 装配）时 load/save 走适配器（statestore.md §5.1 P1，见
// state_index.go）；nil = 本地 JSON 落盘（单节点零回归）。
// rebuildSubtree 按**真实磁盘**重建 userRel 子树（目录 rename 的目标侧投影，设计 2026-10-30 D2）。
// 调用方应先 removePrefix 源前缀；本方法只负责把目标子树重新登记进索引（幂等覆盖）。
//
// 锁内做磁盘列举（rename 低频；与 removePrefix 的标签清理同类权衡，已在设计文档记档）。
func (ix *searchIndex) rebuildSubtree(owner, userRel, volume string, root *storage.Root, tnt *storage.Tenant) {
	if root == nil {
		return
	}
	ix.mu.Lock()
	defer ix.mu.Unlock()
	oi := ix.owners[owner]
	if oi == nil {
		ix.markSnapshotStaleLocked(owner)
		return // 索引未构建 ⇒ 首次搜索会全量构建
	}
	newOI := cloneOwnerIndexLocked(oi)
	newOI.entries[userRel] = &indexEntry{name: userRel, base: path.Base(userRel), isDir: true}
	ix.ensureParentsLocked(newOI, userRel)
	userRoot := "user"
	if tnt != nil {
		userRoot = tnt.UserRoot()
	}
	ix.walkUserRoot(owner, root, userRoot, volume, userRel, tnt, newOI)
	ix.owners[owner] = newOI
	ix.markDirtyLocked(owner)
}

// stats 返回索引可观测规模：在内存中的 owner 数与条目总数。
func (ix *searchIndex) stats() (owners, entries int) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	owners = len(ix.owners)
	for _, oi := range ix.owners {
		if oi != nil {
			entries += len(oi.entries)
		}
	}
	return owners, entries
}

// setMaxOwners 设置 LRU 容量并立即淘汰（测试/装配用；<=0 忽略）。
func (ix *searchIndex) setMaxOwners(n int) {
	if n <= 0 {
		return
	}
	ix.mu.Lock()
	defer ix.mu.Unlock()
	ix.maxOwners = n
	ix.evictOwnersLocked()
}

// touchOwnerLocked 提升 owner 热度并在超容时淘汰最旧（调用方持 ix.mu）。
// 淘汰只丢内存索引（快照/gen 保留）⇒ 下次访问按需重建。
func (ix *searchIndex) touchOwnerLocked(owner string) {
	if ix.ownerOrder == nil {
		return
	}
	if e, ok := ix.ownerElems[owner]; ok {
		ix.ownerOrder.MoveToFront(e)
		return
	}
	ix.ownerElems[owner] = ix.ownerOrder.PushFront(owner)
	ix.evictOwnersLocked()
}

// evictOwnersLocked 淘汰超出容量的最旧 owner（调用方持 ix.mu）。
func (ix *searchIndex) evictOwnersLocked() {
	for ix.ownerOrder.Len() > ix.maxOwners {
		back := ix.ownerOrder.Back()
		if back == nil {
			return
		}
		old, _ := back.Value.(string)
		ix.ownerOrder.Remove(back)
		delete(ix.ownerElems, old)
		delete(ix.owners, old)
		delete(ix.built, old)
		delete(ix.pendingSave, old)
	}
}

func (ix *searchIndex) ensureOwner(owner string) *ownerIndex {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if ix.built[owner] {
		ix.touchOwnerLocked(owner)
		return ix.owners[owner]
	}
	if !ix.snapshotStale[owner] {
		if oi, ok := ix.tryLoadSnapshotLocked(owner); ok {
			ix.owners[owner] = oi
			ix.built[owner] = true
			ix.touchOwnerLocked(owner)
			return oi
		}
	}
	// 全量构建：owner 视图逐卷 WalkDir user 桶。
	oi := ix.buildLocked(owner)
	ix.owners[owner] = oi
	ix.built[owner] = true
	delete(ix.snapshotStale, owner)
	ix.touchOwnerLocked(owner)
	ix.saveOwnerSnapshotLocked(owner, oi)
	return oi
}

// tryLoadSnapshotLocked 尝试载入持久化快照（调用方持 ix.mu）：代际不匹配/缺失/损坏 ⇒ false。
func (ix *searchIndex) tryLoadSnapshotLocked(owner string) (*ownerIndex, bool) {
	tnt := ix.tenant0(owner)
	if tnt == nil {
		return nil, false
	}
	var entries map[string]*indexEntry
	var snapGen uint64
	var ok bool
	if ix.persist != nil {
		entries, snapGen, ok = ix.persist.load(owner)
	} else {
		entries, snapGen, ok = loadIndexSnapshot(tnt, owner)
	}
	if !ok {
		return nil, false
	}
	// 代际校验：失效后（即使快照删除失败/被复活）不得载入旧快照。
	if snapGen != ix.gen[owner] {
		ix.logger().Debug("索引快照代际过期，忽略并重建",
			"owner", owner, "snap_gen", snapGen, "gen", ix.gen[owner])
		return nil, false
	}
	ix.logger().Debug("索引载入持久化快照", "owner", owner, "entries", len(entries))
	return &ownerIndex{entries: entries}, true
}

// saveOwnerSnapshotLocked 落盘 owner 快照（失败仅日志——快照是加速层）。
func (ix *searchIndex) saveOwnerSnapshotLocked(owner string, oi *ownerIndex) {
	tnt := ix.tenant0(owner)
	if tnt == nil {
		return
	}
	var serr error
	if ix.persist != nil {
		serr = ix.persist.save(owner, oi.entries, ix.gen[owner])
	} else {
		serr = saveIndexSnapshot(tnt, owner, oi.entries, ix.gen[owner])
	}
	if serr != nil {
		ix.logger().Warn("索引快照落盘失败", "owner", owner, "error", serr)
	}
}

// invalidate 使 owner 索引失效（装配层旁路写后调用；下次访问全量重建）。
// 同时删除持久化快照（防下次 ensureOwner 载入**过期快照**——失效语义要求全量重建）。
func (ix *searchIndex) invalidate(owner string) {
	ix.mu.Lock()
	delete(ix.built, owner)
	delete(ix.owners, owner)
	delete(ix.pendingSave, owner)
	if e, ok := ix.ownerElems[owner]; ok {
		ix.ownerOrder.Remove(e)
		delete(ix.ownerElems, owner)
	}
	ix.gen[owner]++ // 代际失效：即使快照删除失败/被复活也不会被载入
	delete(ix.snapshotStale, owner)
	ix.mu.Unlock()
	ix.deleteSnapshot(owner)
}

// invalidateAll 使**全部 owner** 的索引失效（对应 `POST /api/volumes/refresh` 无参：
// 卷维度刷新无法精确映射到 owner，保守全清）。
//
// 语义：清空内存 + 删除**全部**磁盘快照（含本进程未知的 owner，见 deleteAllSnapshots）⇒
// 重启后首次搜索也不会载入陈旧快照。
func (ix *searchIndex) invalidateAll() {
	ix.mu.Lock()
	owners := make([]string, 0, len(ix.owners))
	for o := range ix.owners {
		owners = append(owners, o)
	}
	ix.owners = map[string]*ownerIndex{}
	ix.built = map[string]bool{}
	ix.ownerOrder = list.New()
	ix.ownerElems = map[string]*list.Element{}
	ix.pendingSave = map[string]bool{}
	if ix.dirty != nil {
		clear(ix.dirty)
	}
	ix.mu.Unlock()
	for _, o := range owners {
		ix.deleteSnapshot(o)
	}
	ix.deleteAllSnapshots()
	ix.logger().Info("搜索索引已全部失效（显式刷新）", "owners", len(owners))
}

// defaultRootDir 返回默认卷根（多租户快照枚举的根）。volSet 未装配 ⇒ 空。
func (ix *searchIndex) defaultRootDir() string {
	if ix.volSet == nil {
		return ""
	}
	vs := ix.volSet()
	if vs == nil {
		return ""
	}
	return vs.Default().RootDir
}

// deleteAllSnapshots 删除**所有** owner 的持久化快照（含本进程未知的 owner）。
// 目的：显式刷新后不仅当前进程重建，重启后的首次搜索也不得载入陈旧快照。
func (ix *searchIndex) deleteAllSnapshots() {
	if ix.persist != nil {
		ix.deleteStateSnapshots()
		return
	}
	rootDir := ix.defaultRootDir()
	if rootDir == "" || ix.tenant0 == nil {
		return
	}
	ents, err := os.ReadDir(rootDir)
	if err != nil {
		return
	}
	for _, e := range ents {
		// **只对真正的租户根**动作（与 storage.ListOwners 同一判据）：卷根下同层还有
		// `meta`/`user`/`cloud` 等保留功能桶，对它们 `TenantFor` 会 fail-closed 并刷
		// `创建租户失败 owner=meta` 的误导 WARN（2026-12-05 真机定位）。
		if e.IsDir() && storage.IsTenantDirName(e.Name()) {
			ix.deleteTenantSnapshots(e.Name())
		}
	}
}

// deleteStateSnapshots 枚举 StateStore 的 index/ 前缀并逐个删除。
func (ix *searchIndex) deleteStateSnapshots() {
	keys, err := ix.persist.list()
	if err != nil {
		ix.logger().Warn("枚举索引快照失败", "error", err)
		return
	}
	for _, k := range keys {
		if derr := ix.persist.deleteKey(k); derr != nil {
			ix.logger().Warn("索引快照删除失败", "key", k, "error", derr)
		}
	}
}

// deleteTenantSnapshots 删除单个 tenant 的 meta/index/*.json（tenant 名非法/不可用 ⇒ no-op）。
func (ix *searchIndex) deleteTenantSnapshots(tenant string) {
	tnt := ix.tenant0(tenant)
	if tnt == nil || tnt.Root() == nil {
		return
	}
	names, err := tnt.Root().ReadDir("meta/index")
	if err != nil {
		return
	}
	for _, n := range names {
		if n.IsDir() || !strings.HasSuffix(n.Name(), ".json") {
			continue
		}
		_ = tnt.Root().Remove("meta/index/" + n.Name())
	}
}

// deleteSnapshot 删除 owner 的持久化快照（best-effort；失败只记日志——正确性由代际保证）。
func (ix *searchIndex) deleteSnapshot(owner string) {
	if ix.persist != nil {
		if err := ix.persist.delete(owner); err != nil {
			ix.logger().Warn("索引快照删除失败（代际校验仍会拒绝它）", "owner", owner, "error", err)
		}
		return
	}
	tnt := ix.tenant0(owner)
	if tnt == nil {
		return
	}
	if rt := tnt.Root(); rt != nil {
		if err := rt.Remove(indexSnapshotRel(owner)); err != nil && !os.IsNotExist(err) {
			ix.logger().Warn("索引快照删除失败（代际校验仍会拒绝它）", "owner", owner, "error", err)
		}
	}
}

// markSnapshotStaleLocked 标记「索引未载入期间写入」，阻止下次 ensureOwner 载入过期快照。
func (ix *searchIndex) markSnapshotStaleLocked(owner string) {
	if ix.snapshotStale == nil {
		ix.snapshotStale = map[string]bool{}
	}
	ix.snapshotStale[owner] = true
}

// cloneOwnerIndexLocked 深拷贝 owner 索引（写路径 copy-on-write 用）：map 本身 + 每条
// entry 值拷贝。**必须深拷贝 entry**：rename 会改 entry 的 name/base 字段，若浅拷贝共享
// 指针，在途 reader 遍历旧 map 时读到的 entry 会被写路径改写（数据竞争）。深拷贝后
// 旧 map 的 entry 指针永不被写（immutable），reader 遍历旧 map 安全。
func cloneOwnerIndexLocked(oi *ownerIndex) *ownerIndex {
	if oi == nil {
		return nil
	}
	ne := make(map[string]*indexEntry, len(oi.entries))
	for k, e := range oi.entries {
		c := *e
		ne[k] = &c
	}
	return &ownerIndex{entries: ne}
}

// upsert 写路径增量：新增/覆盖一个文件条目，并顺带补父目录链（旧 WalkDir 语义：
// 新建文件到新目录后，该目录在搜索中作为目录条目可见）。
//
// 并发模型（审查 P1 修复）：**copy-on-write**——持锁深拷贝 entries → 修改副本 →
// 替换 ix.owners[owner] 指针。reader（searchLocked/list/saveAll）遍历的是替换前的
// 旧 map（immutable，永不被写），并发安全无 runtime fatal。
func (ix *searchIndex) upsert(owner, rel string, size, modTime int64, volume string, root *storage.Root, fullRel string) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	oi := ix.owners[owner]
	if oi == nil {
		ix.markSnapshotStaleLocked(owner)
		return // 索引尚未构建（首次搜索会全量构建），无需增量
	}
	relKey := filepath.ToSlash(rel)
	newOI := cloneOwnerIndexLocked(oi)
	name := relKey
	var tokens []string
	if ix.content && root != nil {
		// 写路径内容索引：从已落盘文件抽样正文词元（与全量构建同源）。
		// fullRel 是含 user 桶前缀的租户根相对路径（OpenDecrypted 需要）。
		tokens = ix.sampleTokens(root, fullRel)
	}
	e := &indexEntry{
		name: name, base: filepath.Base(name),
		size: size, modTime: modTime, volume: volume, contentTokens: tokens,
	}
	// 覆盖写会重建条目：从 tagsStore 重新合并标签（打标不随内容覆盖丢失）。
	if ix.tenant0 != nil {
		if tnt := ix.tenant0(owner); tnt != nil {
			e.tags = ix.svc.tagsFor(owner, tnt, name)
		}
	}
	newOI.entries[name] = e
	ix.ensureParentsLocked(newOI, name)
	ix.owners[owner] = newOI
	ix.markDirtyLocked(owner)
}

// upsertDir 写路径增量：mkdir 后登记目录条目（父目录链顺带补全）。
// 与 upsert 区别：只登记目录（不覆盖文件条目），目录条目 isDir=true（无 size/mtime/checksum）。
// 并发模型同 upsert：copy-on-write 替换指针。
func (ix *searchIndex) upsertDir(owner, rel string) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	oi := ix.owners[owner]
	if oi == nil {
		ix.markSnapshotStaleLocked(owner)
		return // 索引尚未构建（首次搜索会全量构建），无需增量
	}
	newOI := cloneOwnerIndexLocked(oi)
	name := filepath.ToSlash(rel)
	if _, ok := newOI.entries[name]; !ok {
		newOI.entries[name] = &indexEntry{name: name, base: filepath.Base(name), isDir: true}
	}
	ix.ensureParentsLocked(newOI, name)
	ix.owners[owner] = newOI
	ix.markDirtyLocked(owner)
}

// ensureParentsLocked 补父目录链（调用方持 ix.mu）：从 name 逐级取父路径，
// 索引中不存在则登记 isDir 目录条目（与全量构建的目录条目同形）。
func (ix *searchIndex) ensureParentsLocked(oi *ownerIndex, name string) {
	dir := filepath.Dir(name)
	for dir != "." && dir != "/" && dir != "" {
		if _, ok := oi.entries[dir]; !ok {
			oi.entries[dir] = &indexEntry{name: dir, base: filepath.Base(dir), isDir: true}
		}
		dir = filepath.Dir(dir)
	}
}

// remove 写路径增量：删除一个文件条目（rmdir/delete）。
// 并发模型同 upsert：copy-on-write 替换指针。
func (ix *searchIndex) remove(owner, rel string) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	oi := ix.owners[owner]
	if oi == nil {
		ix.markSnapshotStaleLocked(owner)
		return
	}
	newOI := cloneOwnerIndexLocked(oi)
	delete(newOI.entries, filepath.ToSlash(rel))
	ix.owners[owner] = newOI
	ix.markDirtyLocked(owner)
}

// removePrefix 写路径增量：删除一个目录子树（rmdir）。
// 并发模型同 upsert：copy-on-write 替换指针。顺带删除子树内全部标签。
func (ix *searchIndex) removePrefix(owner, rel string) {
	ix.mu.Lock()
	oi := ix.owners[owner]
	if oi == nil {
		ix.markSnapshotStaleLocked(owner)
		ix.mu.Unlock()
		return
	}
	newOI := cloneOwnerIndexLocked(oi)
	prefix := filepath.ToSlash(rel)
	var removed []string
	for k := range newOI.entries {
		if k == prefix || strings.HasPrefix(k, prefix+"/") {
			delete(newOI.entries, k)
			removed = append(removed, k)
		}
	}
	ix.owners[owner] = newOI
	ix.markDirtyLocked(owner)
	ix.mu.Unlock()
	// 标签清理是磁盘 I/O（每条目一次 remove）：**必须锁外**执行（审计 2026-10-29 P2-3）——
	// 持 ix.mu 做 N 次文件删除会阻塞全部搜索与写索引（rmdir 大目录时尤为严重）。
	if tnt := ix.tenant0(owner); tnt != nil {
		for _, k := range removed {
			deleteTagsFromStore(tnt, k)
		}
	}
}

// 注：旧的 `searchIndex.rename`（内存搬移/子树前缀搬移）已删除（设计 2026-10-30 Phase 2）：
// 目录 rename 由 Root 事件投影覆盖——`applyDirRename` = 删源前缀 + `rebuildSubtree` 按真实
// 磁盘重建目标子树；单文件 rename 由事件 upsert 目标。保留它只会成为「第二实现」（无调用方）。

// buildLocked 全量构建 owner 索引（调用方持 ix.mu）。owner 视图逐卷 WalkDir user 桶，
// 跳过在途临时文件（.inflight-*.part）；目录条目与文件条目分别登记（目录用独立 isDir
// 标记，搜索时目录条目只列一次）。owner 租户不可用返回空索引（非 nil，保证 nil 安全）。
// 构建后从 tagsStore 合并标签（meta/tags 由默认卷权威持有；见 walkUserRoot 的 tagTnt）。
func (ix *searchIndex) buildLocked(owner string) *ownerIndex {
	ix.rebuilds.Add(1)
	oi := &ownerIndex{entries: map[string]*indexEntry{}}
	if ix.tenant0 == nil {
		return oi
	}
	baseTnt := ix.tenant0(owner)
	if baseTnt == nil || baseTnt.Root() == nil {
		return oi
	}

	// 单卷（volSet nil）：唯一根 user 桶。
	if ix.volSet == nil || ix.volSet() == nil {
		ix.walkUserRoot(owner, baseTnt.Root(), baseTnt.UserRoot(), "", "", baseTnt, oi)
		return oi
	}
	// 多卷：owner 视图逐卷（默认卷在前）；同 rel 唯一（AD-4），后卷同名条目跳过
	// （目录条目跨卷并存时只记默认卷命中——搜索目录条目不绑卷，无需区分）。
	seen := map[string]bool{}
	for _, v := range volume.AllowedVolumes(ix.volSet().All(), owner) {
		tnt := ix.tenant(v.Name, owner)
		if tnt == nil || tnt.Root() == nil {
			continue
		}
		// 只搜 user 桶存在的卷（只读探测，不创建租户目录）。
		if _, err := tnt.Root().Stat(tnt.UserRoot()); err != nil {
			continue
		}
		ix.walkUserRoot(owner, tnt.Root(), tnt.UserRoot(), v.Name, "", baseTnt, oi)
		_ = seen // 目录条目去重在 walkUserRoot 内经 oi.entries 判定
	}
	return oi
}

// walkUserRoot 递归遍历 user 桶，把文件/目录登记进 oi。
// volume 为空 = 单卷（旧装配）。dirRel 是相对 user 桶的路径前缀（"" = 根）。
// tagTnt 是默认卷权威租户（标签 store 落点；nil = 跳过标签合并，零回归）。
func (ix *searchIndex) walkUserRoot(owner string, root *storage.Root, userRoot, volume, dirRel string, tagTnt *storage.Tenant, oi *ownerIndex) {
	rel := userRoot
	if dirRel != "" {
		rel = userRoot + "/" + dirRel
	}
	entries, err := root.ReadDir(rel)
	if err != nil {
		return // 目录不可读（正常空目录返回空）；静默跳过与旧 searchWalkDirCallback 同语义
	}
	w := &ownerWalk{svc: ix.svc, owner: owner, root: root, userRoot: userRoot, tagTnt: tagTnt, oi: oi}
	for _, e := range entries {
		name := e.Name()
		if IsInflightTempName(name) {
			continue // 在途临时文件不参与（与列表/搜索旧语义一致）
		}
		child := dirRel
		if child != "" {
			child += "/"
		}
		child += name
		key := filepath.ToSlash(child)
		if e.IsDir() {
			ix.walkUserRootDirEntry(w, volume, child, key, name)
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		ix.walkUserRootFileEntry(w, key, name, volume, info)
	}
}

// ownerWalk 是 owner 索引遍历的共享上下文（S107：收敛 walkUserRootDirEntry /
// walkUserRootFileEntry 多参数；root/userRoot/tagTnt/oi 在遍历全程不变）。
type ownerWalk struct {
	svc      *Service
	owner    string
	root     *storage.Root
	userRoot string
	tagTnt   *storage.Tenant
	oi       *ownerIndex
}

// walkUserRootDirEntry 登记目录条目（跨卷并存时只登记一次——isDir 条目不绑卷，搜索去重语义）
// 并递归遍历子树。
func (ix *searchIndex) walkUserRootDirEntry(w *ownerWalk, volume, child, key, name string) {
	if _, exists := w.oi.entries[key]; !exists {
		w.oi.entries[key] = &indexEntry{name: key, base: name, isDir: true}
	}
	ix.walkUserRoot(w.owner, w.root, w.userRoot, volume, child, w.tagTnt, w.oi)
}

// walkUserRootFileEntry 构建单个文件条目（内容词元抽样 + 全量构建时从 tagsStore 合并标签）
// 并登记进 oi。索引只是缓存，store 是标签权威；fullRel = userRoot+"/"+key（与全量构建同源）。
func (ix *searchIndex) walkUserRootFileEntry(w *ownerWalk, key, name, volume string, info os.FileInfo) {
	tokens := ix.sampleTokens(w.root, w.userRoot+"/"+key)
	e := &indexEntry{
		name: key, base: name,
		size: info.Size(), modTime: info.ModTime().UnixNano(), volume: volume,
		contentTokens: tokens,
	}
	// 全量构建时从 tagsStore 合并标签（索引只是缓存，store 是权威）。
	if w.tagTnt != nil {
		e.tags = w.svc.tagsFor(w.owner, w.tagTnt, key)
	}
	w.oi.entries[key] = e
}

// checksumLookup 按（卷, user 桶内相对路径）**惰性**取整文件 checksum：每次 O(1) 台账读，
// 不做全量快照拷贝（此前 `Search` 每请求 `GetAll()` + 按卷拆分 = O(N) 拷贝，见设计审计）。
// 卷名为空（单卷装配）或未命中 ⇒ ""。
type checksumLookup func(vol, rel string) string

// search 按 q（已小写）在 owner 索引中匹配，返回与旧 Search 逐字一致的 ListResult：
// 文件条目 name = 完整相对路径（ToSlash），带 size/mtime/checksum/volume；目录条目
// IsDir=true、name = 相对 user 桶路径、Volume 空。结果排序：先文件后目录？——**与旧语义
// 一致**：旧实现按 WalkDir 序遍历（先父后子、按目录深度优先），本实现按 name 字典序
// 稳定排序（可预测、与 List 的 name asc 排序观感一致；契约测试不锁序）。
func (ix *searchIndex) search(owner, qLower, tag string, cs checksumLookup) []FileInfo {
	// 先目录后文件、按 name 字典序：与 List 的 sortFileEntries(name asc) 对齐。
	out := ix.searchLocked(owner, qLower, tag, cs)
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir // 目录在前
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// searchLocked 是 search 的底层实现（不含排序，供 list 复用目录/文件条目构造逻辑）。
// tag 非空时要求 entry.tags 精确含该标签（与 q 的 base/contentTokens 匹配 AND 组合）。
func (ix *searchIndex) searchLocked(owner, qLower, tag string, cs checksumLookup) []FileInfo {
	oi := ix.ensureOwner(owner)
	if oi == nil {
		return nil
	}
	out := make([]FileInfo, 0, 8) // 恒非 nil：空结果也是空切片（ListResult.Files 契约）
	for _, e := range oi.entries {
		if !ix.searchEntryMatch(e, qLower, tag) {
			continue
		}
		// 按条目所属卷取 checksum（§15.1.1：同名文件跨卷不串）。
		out = append(out, searchEntryToFileInfo(e, cs))
	}
	return out
}

// searchEntryMatch 判断单个索引条目是否命中标签与查询词（均不匹配返回 false）。
// 标签精确匹配；q 为空（仅按 tag 过滤）放行，否则匹配 base 或内容词元。
func (ix *searchIndex) searchEntryMatch(e *indexEntry, qLower, tag string) bool {
	if tag != "" && !tagsContain(e.tags, tag) {
		return false
	}
	if qLower != "" && !strings.Contains(strings.ToLower(e.base), qLower) {
		if !ix.content || !tokensContain(e.contentTokens, qLower) {
			return false
		}
	}
	return true
}

// searchEntryToFileInfo 把索引条目转为搜索结果 FileInfo：目录不绑卷、文件带 checksum。
func searchEntryToFileInfo(e *indexEntry, cs checksumLookup) FileInfo {
	if e.isDir {
		return FileInfo{Name: e.name, IsDir: true}
	}
	fi := FileInfo{Name: e.name, Size: e.size, ModTime: e.modTime, Volume: e.volume}
	if cs != nil {
		fi.Checksum = cs(e.volume, e.name)
	}
	return fi
}

// setTags 写路径增量：替换一个文件条目的标签（COW 替换指针，与 upsert 同并发模型）。
// 变异②：原地改 entry.tags（非 COW）→ 在途 reader 数据竞争（并发测试 -race 红）。
func (ix *searchIndex) setTags(owner, rel string, tags []string) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	oi := ix.owners[owner]
	if oi == nil {
		ix.markSnapshotStaleLocked(owner)
		return // 索引尚未构建（首次搜索会全量构建），无需增量
	}
	newOI := cloneOwnerIndexLocked(oi)
	key := filepath.ToSlash(rel)
	if e, ok := newOI.entries[key]; ok {
		// 替换切片引用（不改旧切片——clone 已深拷贝 entry，旧 map 的 entry 永不被写）。
		e.tags = tags
	}
	ix.owners[owner] = newOI
	ix.markDirtyLocked(owner)
}

// saveAll 保存全部已构建 owner 的快照（幂等；供装配层周期调用/全量固化）。
func (ix *searchIndex) saveAll() int {
	ix.mu.Lock()
	owners := make([]string, 0, len(ix.built))
	for o := range ix.built {
		owners = append(owners, o)
	}
	ix.mu.Unlock()
	return ix.saveOwners(owners)
}

// saveDirty 只保存**写路径增量后置脏**的 owner（`SaveDirtyIndexSnapshots`，debounce 1s）。
// 崩溃窗口从「周期 interval（默认 5m）」缩到 debounce；无变更时零 I/O。
func (ix *searchIndex) saveDirty() int {
	ix.mu.Lock()
	owners := make([]string, 0, len(ix.pendingSave))
	for o := range ix.pendingSave {
		if ix.built[o] {
			owners = append(owners, o)
		}
	}
	ix.mu.Unlock()
	if len(owners) == 0 {
		return 0
	}
	return ix.saveOwners(owners)
}

// ownerSnapshot 是一次保存所需的一致快照（entries 深拷贝 + 代际）。
type ownerSnapshot struct {
	oi  *ownerIndex
	gen uint64
}

// saveOwners 保存指定 owner 的快照。锁内取深拷贝 + 代际，锁外写盘（不阻塞搜索/写索引）；
// 保存成功后仅当代际未变才清 pendingSave（防清掉「保存之后的新写入」标记）。
func (ix *searchIndex) saveOwners(owners []string) int {
	ix.mu.Lock()
	snaps := make(map[string]ownerSnapshot, len(owners))
	for _, o := range owners {
		if oi := ix.owners[o]; oi != nil {
			snaps[o] = ownerSnapshot{oi: cloneOwnerIndexLocked(oi), gen: ix.gen[o]}
		}
	}
	ix.mu.Unlock()

	saved := 0
	for _, o := range owners {
		sn, ok := snaps[o]
		if !ok {
			continue
		}
		tnt := ix.tenant0(o)
		if tnt == nil {
			continue
		}
		var serr error
		if ix.persist != nil {
			serr = ix.persist.save(o, sn.oi.entries, sn.gen)
		} else {
			serr = saveIndexSnapshot(tnt, o, sn.oi.entries, sn.gen)
		}
		if serr != nil {
			ix.logger().Warn("索引快照保存失败", "owner", o, "error", serr)
			continue
		}
		saved++
		ix.mu.Lock()
		if ix.gen[o] == sn.gen {
			delete(ix.pendingSave, o)
		}
		ix.mu.Unlock()
	}
	return saved
}

// indexForService 把 Service 侧能力注入索引容器（Service 构造时调用）。
func (s *Service) indexForService() {
	s.index = newSearchIndex(
		s,
		func() *slog.Logger { return s.rt.logger() },
		func() VolumeSet { return s.rt.volSet() },
		func(volName, owner string) *storage.Tenant { return s.rt.volumeTenant(volName, owner) },
		func(owner string) *storage.Tenant { return s.rt.tenantOf(owner) },
		s.rt.contentIndexEnabled(),
	)
}

// InvalidateIndex 使 owner 的文件索引失效（装配层旁路写——版本恢复等不经领域写路径的
// 落盘——后调用；下次搜索/列表全量重建）。暴露给装配层（pkg/server）使用。
func (s *Service) InvalidateIndex(owner string) {
	if s.index != nil {
		s.index.invalidate(owner)
	}
}

// InvalidateAllIndexes 使全部 owner 的搜索索引失效（`POST /api/volumes/refresh` 联动）。
// 卷维度刷新无法精确映射到 owner ⇒ 保守全清；下次搜索按需重建（读一次磁盘）。
func (s *Service) InvalidateAllIndexes() {
	if s.index != nil {
		s.index.invalidateAll()
	}
}

// IndexStats 返回搜索索引的可观测规模（`/metrics`）：内存 owner 数、条目总数、全量重建次数。
func (s *Service) IndexStats() (owners, entries int, rebuilds uint64) {
	if s == nil || s.index == nil {
		return 0, 0, 0
	}
	o, e := s.index.stats()
	return o, e, s.index.rebuilds.Load()
}

// SaveDirtyIndexSnapshots 只落盘「写后置脏」的索引快照（debounce 循环调用）。
func (s *Service) SaveDirtyIndexSnapshots() int {
	if s.index == nil {
		return 0
	}
	return s.index.saveDirty()
}

// sampleTokens 内容索引抽样（roadmap P2）：content 开关关闭或文件 >4MiB 时返回 nil
// （大文件只索引头部采样——避免全量读入）。读取首 4KiB，抽取字母数字词元（小写，
// ≥2 字符）。失败（非文本/不可读）静默返回 nil。
func (ix *searchIndex) sampleTokens(root *storage.Root, rel string) []string {
	if !ix.content {
		return nil
	}
	rc, err := root.OpenDecrypted(rel)
	if err != nil {
		return nil
	}
	defer rc.Close()
	buf := make([]byte, 4<<10)
	n, _ := io.ReadFull(rc, buf)
	if n <= 0 {
		return nil
	}
	// 采样文本近似（二进制文件可能含任意字节——按字母数字段切分，全数字/过短段丢弃）。
	var toks []string
	cur := strings.Builder{}
	flush := func() {
		if cur.Len() >= 2 {
			toks = append(toks, strings.ToLower(cur.String()))
		}
		cur.Reset()
	}
	for _, b := range buf[:n] {
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') {
			cur.WriteByte(b)
		} else {
			flush()
		}
	}
	flush()
	return toks
}

// tokensContain 判断词元列表是否含 q 的子串（小写匹配）。
func tokensContain(tokens []string, qLower string) bool {
	for _, t := range tokens {
		if strings.Contains(t, qLower) {
			return true
		}
	}
	return false
}

// timeNow 是当前时间（独立函数便于测试注入/替换）。
func timeNow() time.Time { return time.Now() }
