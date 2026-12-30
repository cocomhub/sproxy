// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 本文件实现缓存池的成组 LRU 淘汰、读保护 pin 与后台淘汰 worker。
//
// 三条不可协商的语义（设计 §11）：
//  1. **只有 clean 可淘汰**：awaiting_upload（尚未上传远端）与 unverified（未与远端核对）
//     以及被读保护 pin 的条目永不因容量被删除。
//  2. **成组淘汰（成员级）**：淘汰单元是同一 (Owner, Volume, Path) 的一组条目（完整条目 +
//     全部部分条目），但**只淘汰组内的 clean 成员**；awaiting_upload/unverified 成员（唯一
//     本地副本 / 待核对）与被 pin 组一律保留，绝不因同组有受保护成员就「连坐」clean 成员
//     （见 evictGroupEligible）。两条组级约束仍然成立：组内任一成员指向池外盘 ⇒ 整组跳过；
//     指定盘淘汰要求整组同盘。
//  3. **物理删除在池锁外执行**：锁内只摘状态库记录并回填记账（Selector.SetUsage，
//     available 回传最近探测值），物理删除交给锁外经盘根句柄的 Remove；删除前复核大小/mtime，
//     **尽力**避免误删并发写入刚转正的新文件（大小与 mtime 都完全一致时无法区分；
//     最坏情况只丢一份缓存，远端仍是真相源）。
//
// 排序键：priority 升序（低优先淘汰）→ 同 priority 的 accessAt 最旧优先 → 身份键兜底
// （结果确定性）。priority 取 Policy 用户规则命中值（按路径解析，体积未知）。
//
// 淘汰与启动重建的并发：Rebuild 期间 `rebuilding` 置位，本轮淘汰直接跳过（不摘记录、
// 不删 staging/物理文件），与写入入口用同一个标志判断。
package cache

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"sort"
	"time"
)

const (
	// DefaultPinLease 是单次 Pin 的默认租约时长。
	//
	// 租约是引用计数泄漏的兜底：调用方忘记 Unpin（panic/提前返回）时，条目在租约到期后
	// 重新可淘汰，容量不会只增不减。正常读者应在操作完成后显式 Unpin。
	DefaultPinLease = 5 * time.Minute
	// DefaultEvictInterval 是后台淘汰 worker 的默认巡检周期。
	DefaultEvictInterval = time.Minute
)

// pinState 是一条文件级读保护的引用计数与租约。
type pinState struct {
	count     int
	expiresAt time.Time
}

// EvictionResult 描述一轮淘汰的结果（供调用方记录日志 / metrics）。
//
// Paths 是本轮**尝试删除**的物理路径（池锁外执行）；单条删除失败只记入返回的 error，
// 不影响其余文件。
type EvictionResult struct {
	// Groups 是被淘汰的成组数（(owner, volume, path) 单元数）。
	Groups int
	// Entries 是被摘除的条目数（完整 + 部分条目）。
	Entries int
	// Bytes 是释放的已记账字节数。
	Bytes int64
	// Paths 是本轮尝试删除的物理文件路径。
	Paths []string
}

// evictionGroup 是同一 (Owner, Volume, Path) 的条目集合（成组淘汰单元）。
type evictionGroup struct {
	key      affinityKey
	entries  []Entry
	storages map[int]struct{}
	priority int
	accessAt int64
	bytes    int64
	// unreachable 表示「源不可达」（可选判定给出 false）：淘汰时排在 LRU 之前。
	unreachable bool
}

// evictedFile 是待删的物理文件及其删除前复核依据。
//
// root/rel 保留盘根句柄 + root 相对名：删除与复核都经句柄执行，根目录被替换为符号链接时
// 不会删到根外（也不受「路径拼接 + 通配」的逃逸面影响）。rel 之外可选 `alts`（备选相对名，
// 仅旧布局迁移失败的 awaiting_upload 条目使用）：主名不存在时依次尝试，命中即删。
type evictedFile struct {
	root  *cacheRoot
	rel   string
	alts  []string
	size  int64
	mtime int64
	// entry 是摘除时的状态记录：物理删除失败时据此恢复记录/记账，避免孤儿文件。
	entry Entry
}

// fromEntry 由条目构造待删文件（含旧布局双路径备选）。
func evictedFileFromEntry(root *cacheRoot, e Entry) evictedFile {
	names := entryLocalNames(e)
	return evictedFile{
		root:  root,
		rel:   names[0],
		alts:  names[1:],
		size:  nonNegative(e.Size),
		mtime: e.MTime,
		entry: e,
	}
}

// path 返回绝对路径（仅用于结果回显/日志，不用于 IO）。
func (f evictedFile) path() string { return f.root.abs(f.rel) }

// evictionBatch 是锁内完成的摘除结果（物理删除由调用方在锁外执行）。
type evictionBatch struct {
	groups  int
	entries int
	bytes   int64
	files   []evictedFile
}

// diskBudget 是某块盘在后台巡检时的用量快照。
type diskBudget struct {
	index  int
	used   int64
	limit  int64
	capped bool
}

// pinLeaseOrDefault 把配置的租约归一到可用值（<=0 用默认）。
func pinLeaseOrDefault(d time.Duration) time.Duration {
	if d <= 0 {
		return DefaultPinLease
	}
	return d
}

// pinKey 把条目身份归一为文件级 pin 键：Part 不参与（同一文件的全部部分条目共享一个
// 读保护计数，与成组淘汰的单元一致）。
func pinKey(ref EntryRef) affinityKey {
	return affinityKey{owner: ref.Owner, volume: ref.Volume, path: ref.Path}
}

// Pin 为 ref 所属文件增加一个读保护引用并刷新租约。
//
// pin 是文件级（忽略 Part）：任一读者 pin 住同一文件的某一条目，整组都不会被淘汰
// （成组淘汰要求整组可淘汰）。池关闭后为空操作。
func (p *Pool) Pin(ref EntryRef) {
	key := pinKey(ref)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	st := p.pins[key]
	st.count++
	st.expiresAt = time.Now().Add(p.pinLease)
	p.pins[key] = st
}

// Unpin 释放一个读保护引用；引用计数归零时移除该 pin。
//
// 租约已过期的 pin 同样可被 Unpin（幂等，不会下溢到负数）。
func (p *Pool) Unpin(ref EntryRef) {
	key := pinKey(ref)
	p.mu.Lock()
	defer p.mu.Unlock()
	st, ok := p.pins[key]
	if !ok {
		return
	}
	st.count--
	if st.count <= 0 {
		delete(p.pins, key)
		return
	}
	p.pins[key] = st
}

// pinnedLocked 报告该文件当前是否被有效 pin（租约未过期）。调用方须持有 p.mu。
func (p *Pool) pinnedLocked(key affinityKey, now time.Time) bool {
	st, ok := p.pins[key]
	return ok && now.Before(st.expiresAt)
}

// purgeExpiredPinsLocked 清理租约已过期的 pin（泄漏兜底）。调用方须持有 p.mu。
func (p *Pool) purgeExpiredPinsLocked(now time.Time) {
	for key, st := range p.pins {
		if !now.Before(st.expiresAt) {
			delete(p.pins, key)
		}
	}
}

// EvictTo 把池内已知盘的已记账字节淘汰到不超过 targetBytes（负值按 0 处理，即清空全部
// 可淘汰条目）；返回本轮结果与被尝试删除的物理路径。
//
// 重建进行中本轮直接跳过（返回零结果、nil error）；池已关闭返回 ErrPoolClosed。
// 单条物理删除失败不中断其余文件的删除，错误汇总返回。
func (p *Pool) EvictTo(targetBytes int64) (EvictionResult, error) {
	return p.evictTo(-1, targetBytes)
}

// evictTo 是 EvictTo 与后台 worker 共用的唯一实现。
//
// fromStorage < 0 表示全部盘（目标为全池已记账字节）；否则只淘汰该盘上的成组条目、
// 目标为该盘已记账字节（跨盘成组的条目一律跳过，保证成组原子性）。
func (p *Pool) evictTo(fromStorage int, targetBytes int64) (EvictionResult, error) {
	return p.evictToCtx(context.Background(), fromStorage, targetBytes)
}

// evictToCtx 是带 ctx 的淘汰入口：ctx 取消（进程关闭/worker 停止）时在**下一批之前**返回，
// 而不是把整轮（可能几十万条）跑完（P1-7：Close 不得被在途淘汰无限期拖住）。
func (p *Pool) evictToCtx(ctx context.Context, fromStorage int, targetBytes int64) (EvictionResult, error) {
	start := time.Now()
	res, err := p.evictToLocked(ctx, fromStorage, targetBytes)
	p.observeEvict(res, time.Since(start))
	return res, err
}

// evictToLocked 是 evictTo 的实现主体（耗时观测包在 evictTo 外层）。
func (p *Pool) evictToLocked(ctx context.Context, fromStorage int, targetBytes int64) (EvictionResult, error) {
	if targetBytes < 0 {
		targetBytes = 0
	}
	// 快速路径：重建期间不碰状态库/物理文件（与写入入口共用同一标志）。
	if p.rebuilding.Load() || ctx.Err() != nil {
		return EvictionResult{}, nil
	}
	batch, err := p.detachForEviction(ctx, fromStorage, targetBytes)
	if err != nil {
		return EvictionResult{}, err
	}
	if batch.entries == 0 {
		return EvictionResult{}, nil
	}
	res := EvictionResult{Groups: batch.groups, Entries: batch.entries, Bytes: batch.bytes}
	for _, f := range batch.files {
		res.Paths = append(res.Paths, f.path())
	}
	p.stats.evictedEntries.Add(int64(res.Entries))
	p.stats.evictedBytes.Add(res.Bytes)
	// 物理删除必须在池锁外执行（detachForEviction 返回时已释放 p.mu）。
	var derr error
	failed := make([]Entry, 0)
	for _, f := range batch.files {
		if rerr := removeEvictedFile(f); rerr != nil {
			derr = errors.Join(derr, rerr)
			failed = append(failed, f.entry)
		}
	}
	if len(failed) > 0 {
		p.restoreEvictedEntries(failed)
	}
	if ferr := p.store.Flush(); ferr != nil {
		derr = errors.Join(derr, ferr)
	}
	return res, derr
}

// detachForEviction 汇总并摘除待淘汰的成组条目、释放记账，返回待删路径。
//
// 锁纪律（P0-2）：候选汇总（按盘过滤 → 成型 → 排序）**全在池锁外**完成——Store.Range
// 只持状态库读锁且不排序、不构造键，因此命中读不会被全表克隆/排序阻塞；摘除阶段回到
// 池锁内按 key **重新取整组并复核**（期间新增成员同样参与判定，保持成组原子性）。
// 物理删除与快照落盘由调用方在锁外完成。
func (p *Pool) detachForEviction(ctx context.Context, fromStorage int, targetBytes int64) (evictionBatch, error) {
	if ctx.Err() != nil {
		return evictionBatch{}, nil
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return evictionBatch{}, ErrPoolClosed
	}
	if p.rebuilding.Load() {
		// 纵深防御：兜住「入口检查后、摘除前刚好开始重建」的窗口。
		p.mu.Unlock()
		return evictionBatch{}, nil
	}
	if fromStorage >= 0 {
		if _, known := p.roots[fromStorage]; !known {
			p.mu.Unlock()
			return evictionBatch{}, fmt.Errorf("cache: 淘汰存储盘 %d 不在池中", fromStorage)
		}
	}
	now := time.Now()
	p.purgeExpiredPinsLocked(now)
	used := p.usedLocked(fromStorage)
	if used <= targetBytes {
		p.mu.Unlock()
		return evictionBatch{}, nil
	}
	// pins 与 roots 都是只读快照（roots Open 后不可变），可在锁外使用。
	pinned := make(map[affinityKey]struct{}, len(p.pins))
	for key := range p.pins {
		pinned[key] = struct{}{}
	}
	roots := p.roots
	epoch := p.rebuildEpoch.Load()
	// **锁内快照**「源可达性」判定：候选收集在锁外执行，直接读 p.reachability 会与
	// SetReachabilityJudge（持锁写）构成数据竞争（-race 实测）。
	judge := p.reachability
	p.mu.Unlock()

	groups := p.collectEvictableGroups(roots, fromStorage, pinned, judge)
	sortEvictionGroups(groups)
	if p.evictWindowHook != nil {
		// 窗口注入点：候选已汇总、尚未重新上锁（供测试制造「收集后组发生变化」的竞态）。
		p.evictWindowHook()
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return evictionBatch{}, ErrPoolClosed
	}
	// 锁外收集期间可能进入/完成了一次重建：旧候选已不可信（状态库/记账可能被整体改写），
	// 本批作废（与 verifiableGroupLocked 同口径的守卫）。
	if p.rebuilding.Load() || p.rebuildEpoch.Load() != epoch {
		p.mu.Unlock()
		return evictionBatch{}, nil
	}
	p.mu.Unlock()
	// 逐组在**各自**的短临界区里摘除（P0-2 目标：淘汰期间命中读峰值不再等于整轮耗时）：
	// 组间释放池锁，读路径可以在两组之间立即穿插；每组摘除前仍在锁内按 key 重取复核。
	return p.detachGroups(ctx, groups, used-targetBytes, fromStorage, epoch), nil
}

// usedLocked 返回淘汰目标的比较基准：指定盘或全池（已知盘）的已记账字节。
func (p *Pool) usedLocked(fromStorage int) int64 {
	if fromStorage >= 0 {
		return nonNegative(p.accounted[fromStorage])
	}
	var total int64
	for idx := range p.roots {
		total += nonNegative(p.accounted[idx])
	}
	return total
}

// collectEvictableGroups 在池锁外汇总可淘汰的成组条目：组内全部条目 clean、未被 pin、
// 全部落在池内已知盘上；指定盘淘汰时还要求整组都在该盘。
//
// 用 Store.Range（未排序、不构造键）而非 Snapshot：候选汇总不再把 O(n log n) 的键构造与
// 排序压进池锁，命中读的抖动随之消失（P0-2）。
func (p *Pool) collectEvictableGroups(roots map[int]*cacheRoot, fromStorage int, pinned map[affinityKey]struct{}, judge ReachabilityJudge) []evictionGroup {
	byKey := make(map[affinityKey]*evictionGroup)
	p.store.Range(func(e Entry) bool {
		key := affinityKey{owner: e.Owner, volume: e.Volume, path: e.Path}
		g, ok := byKey[key]
		if !ok {
			g = &evictionGroup{key: key, storages: make(map[int]struct{})}
			byKey[key] = g
		}
		g.entries = append(g.entries, e)
		g.storages[e.Storage] = struct{}{}
		return true
	})
	groups := make([]evictionGroup, 0, len(byKey))
	for key, g := range byKey {
		if _, isPinned := pinned[key]; isPinned {
			continue
		}
		if !evictGroupEligible(g.entries, g.storages, roots, fromStorage) {
			continue
		}
		g.priority = p.cfg.Policy.priorityOf(key.path)
		g.accessAt = groupAccessAt(g.entries)
		g.bytes = groupBytes(g.entries)
		// 源可达性（可选）：不可达 ⇒ 抢先淘汰。整组取「任一条目不可达」即不可达 —— 同文件的
		// 多个条目共享同一逻辑对象，一条不可达通常意味着该对象的副本已无归属。
		if judge != nil {
			ref := EntryRef{Owner: key.owner, Volume: key.volume, Path: key.path}
			g.unreachable = !judge(ref)
		}
		groups = append(groups, *g)
	}
	return groups
}

// evictGroupEligible 判定该组是否**有可淘汰成员**（纯函数，可在池锁外调用）。
//
// 淘汰单位是**条目**，不是文件组：组内 `clean` 成员（已完成上传 + 核对一致）都可淘汰，
// `awaiting_upload`（唯一本地副本）/`unverified`（待核对）成员保留。旧实现要求**整组全 clean**，
// 于是同文件的 clean 整文件条目会被一个 `awaiting_upload`/`unverified` 窗口条目**连坐** ⇒ 永远
// 淘汰不掉（缓存目的是加速常用内容，唯一副本之外的都该让位）。
//
// 仍然保留的两条组级约束：
//   - 组内任一成员指向池外盘 ⇒ 整组跳过（物理文件不可控，无法安全删除）；
//   - 指定盘淘汰（fromStorage>=0）要求整组同盘（避免半份文件跨盘游走）。
func evictGroupEligible(entries []Entry, storages map[int]struct{}, roots map[int]*cacheRoot, fromStorage int) bool {
	if fromStorage >= 0 {
		if len(storages) != 1 {
			return false // 跨盘组不参与单盘淘汰
		}
		if _, ok := storages[fromStorage]; !ok {
			return false
		}
	}
	for _, e := range entries {
		if _, known := roots[e.Storage]; !known {
			return false // 指向池外盘的记录：物理文件不可控，不淘汰
		}
	}
	return len(evictableEntries(entries)) > 0
}

// evictableEntries 返回组内**可淘汰**的成员（只允许 clean）。
//
// `awaiting_upload` 是尚未上传远端的唯一副本（删了就丢数据）；`unverified` 尚未与远端核对，
// 删除后无法证明可重建。两者都保留，等补传/核对收敛为 clean 后自然可淘汰。
func evictableEntries(entries []Entry) []Entry {
	out := make([]Entry, 0, len(entries))
	for _, e := range entries {
		if e.State == StateClean {
			out = append(out, e)
		}
	}
	return out
}

// evictLockBudget 是单次持锁摘除的时间片上限。
//
// 折中：逐组独立加锁会让 20 万组的锁获取/释放开销抵消收益；整轮一把锁又会让命中读等待
// 整轮耗时（旧实现在 200k 条目实测 700ms+）。按时间片持锁（约 1ms）后释放，使**读路径
// 峰值 ≈ 时间片 + 单组成本**，与条目总数无关，同时把锁开销摊薄到每片数十组。
const evictLockBudget = time.Millisecond

// sliceBudget 返回淘汰时间片的生效预算（实例注入优先，0 ⇒ 内置默认）。
func (p *Pool) sliceBudget() time.Duration {
	if p.evictSliceBudget != 0 {
		return p.evictSliceBudget
	}
	return evictLockBudget
}

// detachGroups 按排序逐组摘除，直到释放字节数达到 overage 或候选耗尽。
//
// 持锁按时间片（evictLockBudget）分段：段间释放 p.mu，命中读不必等整轮淘汰结束
// （P0-2 的核心收益；旧实现把全表快照 + 全部摘除压在同一个临界区）。每组摘除前仍在
// 锁内按 key 重新取整组并复核（MEDIUM-1：沿用本次淘汰范围 fromStorage；组内出现另一盘
// 成员即拒绝），并比对重建代际 epoch（窗口内重建过 ⇒ 剩余批次作废）。
func (p *Pool) detachGroups(ctx context.Context, groups []evictionGroup, overage int64, fromStorage int, epoch uint64) evictionBatch {
	var batch evictionBatch
	i := 0
	for i < len(groups) && batch.bytes < overage {
		if ctx.Err() != nil {
			break // 关闭/取消：已摘除的条目照常删除，剩余候选留待下次
		}
		done, ok := p.detachGroupSlice(ctx, groups[i:], overage, fromStorage, epoch, &batch)
		if !ok {
			break // 池关闭/重建代际变化：剩余候选一律作废
		}
		if done == 0 {
			break // 防御：空片不得导致原地循环
		}
		i += done
	}
	return batch
}

// detachGroupSlice 在**一个**持锁片内连续摘除若干组（累计字节达到 overage 即停），返回
// 本片处理的组数与池状态是否仍有效。
func (p *Pool) detachGroupSlice(ctx context.Context, groups []evictionGroup, overage int64, fromStorage int, epoch uint64, batch *evictionBatch) (int, bool) {
	if ctx.Err() != nil {
		return 0, true // 正常结束（不是池状态失效）：由调用方按「本片无进展」收尾
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.rebuilding.Load() || p.rebuildEpoch.Load() != epoch {
		return 0, false
	}
	deadline := time.Now().Add(p.sliceBudget())
	now := time.Now()
	p.purgeExpiredPinsLocked(now)
	touched := make(map[int]struct{})
	// evictedFiles 只累计**本时间片**被整组摘除的文件键：淘汰路径上 `evictGroupEligible`
	// 已要求整组全部 clean，摘除后该文件必然已无任何条目 ⇒ 直接 Unbind，无需查
	// `KeysForFile`（P1：旧实现每片拿累积批次重建切片并逐条建索引/排序，20 万条目淘汰
	// 从 2.1s 退化到 9.5s，pprof 占比 44.8%）。
	evictedFiles := make(map[affinityKey]struct{})
	done := 0
	for idx, g := range groups {
		if batch.bytes >= overage {
			break
		}
		// **每片至少处理一组**（`idx > 0` 才判预算）：预算只用于「让出锁」，不能造成
		// 「零进展片」——`detachGroups` 会把 `done == 0` 当成「无法推进」而**中止整轮**
		// 淘汰。`deadline` 在进循环前刚取，若此刻发生一次 >1ms 的停顿（GC STW / 调度
		// 抢占；CI `-race` 高负载下常态）就会零进展退出（CI 实测：EvictTo(0) 只淘汰
		// 约 1/3，`淘汰后亲和必须清空：1348`）。
		if idx > 0 && time.Now().After(deadline) {
			break
		}
		done++
		entries, ok := p.revalidateEvictGroupLocked(g, now, fromStorage)
		if !ok {
			continue
		}
		p.detachGroupEntriesLocked(entries, batch, touched)
		// 整组都被摘除才 Unbind；有受保护成员保留时绑定仍被引用（它的亲和盘还有条目）。
		if len(evictableEntries(entries)) == len(entries) {
			evictedFiles[g.key] = struct{}{}
		}
	}
	for idx := range touched {
		p.syncUsageLocked(idx)
	}
	for key := range evictedFiles {
		p.sel.Unbind(EntryRef{Owner: key.owner, Volume: key.volume, Path: key.path})
	}
	return done, true
}

// revalidateEvictGroupLocked 在池锁内按候选组的条目快照重取整组并复核可淘汰性。
//
// 组变化判据（等价于旧的 `KeysForFile + 逐键 getByKey`，但成本与组大小而非总条目数相关）：
// 先比较文件级条目**计数**（`Store.KeyCountForFile`，O(1)），再逐键取当前记录——键唯一，
// 因此「计数相同且旧键全在」⇒ 没有新成员；任一步不符即本轮跳过该组（下一轮重新汇总）。
// 调用方须持有 p.mu。
func (p *Pool) revalidateEvictGroupLocked(candidate evictionGroup, now time.Time, fromStorage int) ([]Entry, bool) {
	if p.pinnedLocked(candidate.key, now) {
		return nil, false
	}
	if len(candidate.entries) == 0 {
		return nil, false
	}
	if got, want := p.store.KeyCountForFile(candidate.key.owner, candidate.key.volume, candidate.key.path),
		len(candidate.entries); got != want {
		return nil, false
	}
	entries := make([]Entry, 0, len(candidate.entries))
	storages := make(map[int]struct{}, len(candidate.entries))
	for _, want := range candidate.entries {
		e, ok := p.store.getByKey(want.Ref().key())
		if !ok {
			return nil, false // 组在复核期间变化：本轮跳过（下一轮重新汇总）
		}
		entries = append(entries, e)
		storages[e.Storage] = struct{}{}
	}
	if !evictGroupEligible(entries, storages, p.roots, fromStorage) {
		return nil, false
	}
	return entries, true
}

// detachGroupEntriesLocked 摘除一组的全部记录并释放记账，追加待删物理路径。
// 调用方须持有 p.mu（组已通过可淘汰判定，条目所在盘均在池内）。
func (p *Pool) detachGroupEntriesLocked(entries []Entry, batch *evictionBatch, touched map[int]struct{}) {
	batch.groups++
	for _, e := range evictableEntries(entries) {
		p.store.Delete(e.Ref())
		p.accounted[e.Storage] -= nonNegative(e.Size)
		touched[e.Storage] = struct{}{}
		batch.entries++
		batch.bytes += nonNegative(e.Size)
		batch.files = append(batch.files, evictedFileFromEntry(p.roots[e.Storage], e))
	}
}

// sortEvictionGroups 按 (priority↑, accessAt↑, 身份键↑) 升序排序（结果确定性）。
func sortEvictionGroups(groups []evictionGroup) {
	sort.Slice(groups, func(i, j int) bool {
		a, b := groups[i], groups[j]
		// 不可达（源已无法解析）优先：它们不可读、纯占容量，没必要等 LRU。
		if a.unreachable != b.unreachable {
			return a.unreachable
		}
		if a.priority != b.priority {
			return a.priority < b.priority
		}
		if a.accessAt != b.accessAt {
			return a.accessAt < b.accessAt
		}
		return lessAffinityKey(a.key, b.key)
	})
}

// lessAffinityKey 按 (owner, volume, path) 字典序比较两个文件级键。
func lessAffinityKey(a, b affinityKey) bool {
	if a.owner != b.owner {
		return a.owner < b.owner
	}
	if a.volume != b.volume {
		return a.volume < b.volume
	}
	return a.path < b.path
}

// groupAccessAt 返回成组的 LRU 时间戳：组内最近一次访问（任一条目被读过即整组变热）。
func groupAccessAt(entries []Entry) int64 {
	var latest int64
	for _, e := range entries {
		if e.AccessAt > latest {
			latest = e.AccessAt
		}
	}
	return latest
}

// groupBytes 返回成组的已记账字节数。
// groupBytes 返回组内**可淘汰**字节数（预算与排序依据；受保护成员不参与）。
func groupBytes(entries []Entry) int64 {
	var total int64
	for _, e := range evictableEntries(entries) {
		total += nonNegative(e.Size)
	}
	return total
}

// restoreEvictedEntries 在物理删除失败时恢复状态记录与记账（先摘后删的补偿）：
// 避免「状态已无、缓存文件残留」的孤儿；若同 ref 已被并发写回，则以新记录为准不覆盖。
func (p *Pool) restoreEvictedEntries(entries []Entry) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	touched := make(map[int]struct{}, len(entries))
	for _, e := range entries {
		if _, exists := p.store.Get(e.Ref()); exists {
			continue // 并发写已提交新记录：不得用旧记录覆盖
		}
		if _, known := p.roots[e.Storage]; !known {
			continue
		}
		if err := p.store.Put(e); err != nil {
			slog.Warn("缓存淘汰删除失败后恢复记录失败", "path", e.Path, "error", err)
			continue
		}
		// 淘汰摘除整组时会 Unbind 文件亲和；恢复记录时同步恢复失败盘绑定，
		// 避免后续写入另选盘导致同一 ref 跨盘分裂（旧文件留在原盘）。
		if berr := p.sel.Bind(e.Ref(), e.Storage); berr != nil {
			slog.Warn("缓存淘汰恢复记录后恢复盘亲和失败", "path", e.Path, "storage", e.Storage, "error", berr)
		}
		p.accounted[e.Storage] += nonNegative(e.Size)
		touched[e.Storage] = struct{}{}
	}
	for idx := range touched {
		p.syncUsageLocked(idx)
	}
	p.mu.Unlock()
}

// removeEvictedFile 删除一条物理文件（经盘根句柄）；删除前复核，**尽力**避免误删并发写入
// 刚转正的新文件。
//
// 复核判据：仍是普通文件；大小等于被摘除条目的大小；条目的 mtime 已知时还要求纳秒级
// mtime 一致（mtime 为 0 的旧记录只按大小判定）。任一不符 ⇒ 文件已被重新写入/替换，
// 保留它（其记录已摘除，随后由读路径的缺失自愈或启动重建重新登记）。
// 大小与 mtime 同时相同的替换无法识别——此时误删只损失缓存内容，远端仍是真相源。
//
// `alts`（旧布局迁移失败的 awaiting_upload 备选名）只在主名**不存在**时尝试；主名存在但不符
// 复核判据即按「已被重新写入」保留、不再看备选（避免删掉预期外的另一份）。备选逐个尝试
// 到首个存在者为止。
func removeEvictedFile(f evictedFile) error {
	info, err := f.root.h.Lstat(f.rel)
	if err != nil && len(f.alts) > 0 {
		return removeEvictedAlt(f)
	}
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("cache: 淘汰检查 %q: %w", f.path(), err)
	}
	if !info.Mode().IsRegular() || info.Size() != f.size {
		return nil
	}
	if f.mtime != 0 && info.ModTime().UnixNano() != f.mtime {
		return nil
	}
	if rerr := f.root.h.Remove(f.rel); rerr != nil {
		if !errors.Is(rerr, fs.ErrNotExist) {
			return fmt.Errorf("cache: 淘汰删除 %q: %w", f.path(), rerr)
		}
	}
	// 删完文件后清理空父目录链（多层容器路径会留下 8–17 层空目录，长期累积即 inode 泄漏）。
	f.root.pruneEmptyParents(f.rel)
	return nil
}

// removeEvictedAlt 在主名不存在时按备选名（旧布局路径）尝试删除一条物理文件。
//
// 复核判据与 removeEvictedFile 相同（普通文件 + 大小 + mtime）；备选名逐条尝试，首个
// 存在的按复核结果删除或保留，不再继续下一个（同一条目只应有一份物理文件）。
func removeEvictedAlt(f evictedFile) error {
	for _, alt := range f.alts {
		removed, err := removeEvictedName(f, alt)
		if err != nil || removed {
			return err
		}
		if _, lerr := f.root.h.Lstat(alt); lerr == nil {
			return nil // 主名存在但不符复核判据 ⇒ 已被重新写入，保留且不再看备选
		}
	}
	return nil
}

// removeEvictedName 对单个物理名做「复核 → 删除 → 清父目录」，返回是否已处理完该条目。
//
// removed=true 表示「删了」或「按复核判据决定保留」——两者都意味着不必再看下一个备选名。
func removeEvictedName(f evictedFile, rel string) (bool, error) {
	info, err := f.root.h.Lstat(rel)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return true, fmt.Errorf("cache: 淘汰检查 %q: %w", f.root.abs(rel), err)
	}
	if !info.Mode().IsRegular() || info.Size() != f.size {
		return true, nil
	}
	if f.mtime != 0 && info.ModTime().UnixNano() != f.mtime {
		return true, nil
	}
	if rerr := f.root.h.Remove(rel); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
		return true, fmt.Errorf("cache: 淘汰删除 %q: %w", f.root.abs(rel), rerr)
	}
	f.root.pruneEmptyParents(rel)
	return true, nil
}

// budgetSnapshot 返回每块盘的后台巡检快照（已记账字节 + 淘汰目标）。
//
// 先持 p.mu 复制记账、再释放锁逐盘查询 Selector（锁序恒为 p.mu → Selector.mu）。
// capped=false 的盘（动态盘/不可用盘）没有按用量的预算，不参与淘汰触发；目标的
// ReserveMin slack 见 Selector.EvictTarget。
func (p *Pool) budgetSnapshot() []diskBudget {
	p.mu.Lock()
	indexes := make([]int, 0, len(p.roots))
	used := make(map[int]int64, len(p.roots))
	for idx := range p.roots {
		indexes = append(indexes, idx)
		used[idx] = nonNegative(p.accounted[idx])
	}
	p.mu.Unlock()
	sort.Ints(indexes)
	out := make([]diskBudget, 0, len(indexes))
	for _, idx := range indexes {
		target, known := p.sel.EvictTarget(idx)
		out = append(out, diskBudget{index: idx, used: used[idx], limit: target, capped: known})
	}
	return out
}

// EvictWorker 是缓存池的后台淘汰 worker：周期性把每块固定盘压回水位内的软上限。
//
// 显式 Start/Stop（或取消 Start 传入的 ctx），**默认不启动**——由装配层决定生命周期。
// 库内绝不自行拉起无生命周期的 goroutine。worker 不持有 p.mu：每轮先取预算快照，再逐盘
// 调用 evictTo（内部自行加锁、锁外删除）。
type EvictWorker struct {
	pool     *Pool
	interval time.Duration
	// roundHook 在每轮结束后被调用，供测试注入确定性观察点（生产恒为 nil）。
	roundHook func()

	// bg 承载启停句柄（唯一实现在 bgloop.go）。
	bg bgLoop
}

// NewEvictWorker 构造后台淘汰 worker（默认周期见 DefaultEvictInterval）。
//
// 构造后必须显式 Start 才会运行；同一 worker 的 Start/Stop 可重复调用（幂等）。
func (p *Pool) NewEvictWorker(interval time.Duration) *EvictWorker {
	if interval <= 0 {
		interval = DefaultEvictInterval
	}
	return &EvictWorker{pool: p, interval: interval}
}

// Start 启动后台淘汰循环（非阻塞）：先立即执行一轮，之后按周期巡检，ctx 取消或 Stop
// 时退出。重复 Start 为空操作。
func (w *EvictWorker) Start(ctx context.Context) {
	runCtx, done, started := w.bg.arm(ctx)
	if !started {
		return // 已在运行：空操作
	}
	go w.loop(runCtx, done)
}

// Stop 停止后台循环并等待其 goroutine 退出（幂等；未启动时为空操作）。
func (w *EvictWorker) Stop() {
	w.bg.stop() // 唯一实现（bgloop.go）
}

// loop 是后台淘汰循环：立即执行一轮，之后按 interval 巡检，ctx 取消即退出。
func (w *EvictWorker) loop(ctx context.Context, done chan struct{}) {
	defer close(done)
	defer w.clearRun(done)
	w.RunOnce(ctx)
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.RunOnce(ctx)
		}
	}
}

// clearRun 在循环退出时复位 running 状态（仅当 done 仍是本次运行的句柄）。
func (w *EvictWorker) clearRun(done chan struct{}) {
	w.bg.clearRun(done) // 唯一实现（bgloop.go）
}

// RunOnce 执行一轮淘汰巡检：逐盘比较已记账字节与软上限，超限则把该盘淘汰到上限。
//
// 重建期间 evictTo 内部直接跳过（与写入入口共用 rebuilding 标志），不会碰 staging 或
// 物理文件。单盘淘汰失败只告警，不中断其它盘；ctx 取消后在**下一块盘之前**收手
// （P1-7：Close/Stop 不被在途淘汰拖住）。
//
// 后台循环与运维手动触发共用这一个实现（`Start` 立即执行一轮，之后按周期调用）。
// evictTrigger 返回该盘的淘汰触发点：used > trigger 时一轮淘汰压到 trigger。
//
// 未配置 ReserveMin 时，limit 与「可分配上限」相等 ⇒ 必须额外留头空间，否则 used 落在
// (limit-size, limit] 的**死区**时永久无法分配、worker 也永不淘汰（真机 2026-12-06：
// 512MB 池 483MB=90%，重复读 0 命中）。headroom 取单条目上限，且不超过 limit/10。
func (w *EvictWorker) evictTrigger(limit int64) int64 {
	if limit <= 0 {
		return 0
	}
	headroom := int64(0)
	if w.pool.cfg.ReserveMin <= 0 {
		headroom = w.pool.cfg.MaxEntryBytes
		if headroom <= 0 || headroom > limit/10 {
			headroom = limit / 10
		}
	}
	trigger := max(limit-headroom, 0)
	return trigger
}

func (w *EvictWorker) RunOnce(ctx context.Context) {
	if w.roundHook != nil {
		defer w.roundHook()
	}
	for _, d := range w.pool.budgetSnapshot() {
		if ctx.Err() != nil {
			return // 取消：不再开新一轮磁盘淘汰（P1-7）
		}
		// 预留「一条新条目」的头部空间再触发淘汰：选盘要求 used+size+reserve ≤ limit
		// （limit = max_bytes×watermark−reserve_min），而旧逻辑只在 used > limit 时淘汰——
		// used 落在 (limit-size, limit] 的**死区**时，新窗口永远分配失败、worker 也永不淘汰
		// （2026-12-06 真机：483MB/512MB=90%，重复读 0 命中）。headroom 取单条目上限，
		// 上限不超过 limit/10（防 MaxEntryBytes=池 1/4 时淘汰过激）。
		trigger := w.evictTrigger(d.limit)
		if !d.capped || d.used <= trigger {
			continue
		}
		res, err := w.pool.evictToCtx(ctx, d.index, trigger)
		if err != nil {
			slog.Warn("缓存淘汰失败", "storage", d.index, "error", err)
			continue
		}
		if res.Entries > 0 {
			slog.Info("缓存淘汰完成", "storage", d.index, "groups", res.Groups,
				"entries", res.Entries, "bytes", res.Bytes)
		}
	}
}
