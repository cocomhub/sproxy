// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 池的写入与清理（BeginWrite/Commit/Purge/Invalidate/Close/记账）（pool.go 拆分，2026-12，纯搬移）。
package cache

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
)

// BeginWrite 为 ref 开启一次写入事务：校验身份/上限/物理名，选盘并预留字节，
// 最后在锁外创建中间文件（.sproxy-staging/<LocalName>.sproxy-staging.<nonce>.tmp）。
//
// 不判定缓存策略（裁决：策略在消费层 CachedFS）。任何返回错误都意味着**本次不缓存**，
// 调用方可在尚未消费输入流时 fail-open 直连远端。重建进行中返回 ErrRebuilding。
func (p *Pool) BeginWrite(ref EntryRef, size int64) (*WriteHandle, error) {
	if p.rebuilding.Load() {
		return nil, ErrRebuilding
	}
	if err := validateWriteRequest(p.cfg.MaxEntryBytes, ref, size); err != nil {
		return nil, err
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, ErrPoolClosed
	}
	idx, err := p.pickStorageLocked(ref, size)
	if err != nil {
		p.mu.Unlock()
		return nil, err
	}
	p.nextResID++
	resID := p.nextResID
	p.pending[resID] = reservation{storage: idx, size: size}
	p.accounted[idx] += size
	p.syncUsageLocked(idx)
	// 硬预算：声明大小 + 该盘此刻的剩余额度。流式源可能写入远超声明的字节，
	// 不设此上限就能用「小声明 + 大写入」绕过磁盘预算。
	maxBytes := p.hardCapLocked(idx, size)
	p.mu.Unlock()

	root, ok := p.roots[idx]
	if !ok {
		// 选盘器已排除打不开的盘；这里是纵深防御（亲和/竞态），按「无可用盘」fail-open。
		p.releaseReservation(resID)
		return nil, ErrNoStorage
	}
	// 落盘前以真实文件系统探测大小写/物理名冲突（任务 2 义务；内存预检不是唯一防线）。
	_, owned := p.store.Get(ref)
	if perr := probeConflict(root.h, ref.LocalName(), owned); perr != nil {
		p.releaseReservation(resID)
		return nil, perr
	}
	stagingRel, file, serr := createStaging(root.h, ref.LocalName())
	if serr != nil {
		p.releaseReservation(resID)
		return nil, serr
	}
	return &WriteHandle{
		pool:       p,
		ref:        ref,
		storage:    idx,
		root:       root,
		finalRel:   ref.LocalName(),
		stagingRel: stagingRel,
		file:       file,
		resID:      resID,
		maxBytes:   maxBytes,
		renameFn:   root.h.Rename,
	}, nil
}

// hardCapLocked 计算一次写入事务允许写入的硬上限（调用方须持有 p.mu）。
//
// 取「声明大小 + 所选盘剩余额度」与单条目上限中的较小者：声明大小保证源至少能写满
// 它声明的内容；剩余额度保证超额写入不会挤占其它条目/把盘写满。MaxEntryBytes<=0
// 时逐盘容量就是唯一硬上界（动态盘容量未知 ⇒ 退化为声明大小）。
func (p *Pool) hardCapLocked(idx int, size int64) int64 {
	cap := size
	if free := p.sel.FreeAfter(idx, size); free > 0 {
		if free > math.MaxInt64-cap {
			cap = math.MaxInt64
		} else {
			cap += free
		}
	}
	if p.cfg.MaxEntryBytes > 0 && cap > p.cfg.MaxEntryBytes {
		cap = p.cfg.MaxEntryBytes
	}
	return cap
}

// CommitMeta 是 Commit 的附加元信息（写穿 awaiting_upload 与补传共用）。
//
// 两个字段都只在 idx.state == StateAwaitingUpload 时写入条目：
//   - LocalHash 是**本地中间文件内容的** sha256 hex（补传前的内容一致性判据）；
//   - RemoteExisted 记录写穿失败收口时「远端是否已存在该对象」（幽灵保护判据，见 Entry）。
//
// 为什么不放 WriteHandle 字段：h.mu 只保护写句柄状态，元信息由调用方在 Commit 时刻确定，
// 作为参数传入与 size/state 同源，避免「先设字段再 Commit」的竞态窗口。
type CommitMeta struct {
	LocalHash     string
	RemoteExisted bool
}

// Commit 登记（或更新）一条**记录级**条目，供外部装配与测试构造不由 WriteHandle 产生的
// 状态（本池生产装配当前无调用方：重建与补传的状态迁移直接经 Store.Put 完成）。
//
// 与 WriteHandle.Commit 的分工不可混用：本方法**只写状态库与记账**，不触碰物理文件；
// 它存在的唯一理由是让**其它包**（`pkg/server` 的运维读面/状态迁移测试）能登记一条
// 没有物理文件的记录——那条路径无法调用未导出的 commitEntry，而改用写事务会强制真实
// 落盘（改变被测语义）。因此它是记录级登记的**唯一导出入口**，不得删除；任何“生产路径
// 写缓存”必须走 WriteHandle.Commit（含转正/冲突探测/预留释放）。
//
// 记账按「新大小 - 旧大小」增量更新：条目此前是否入账不改变语义（同 ref 的旧记录
// 会先被抵扣）。落盘：`StateAwaitingUpload` **同步落盘**（唯一本地副本，崩溃窗口不得丢），
// 其余状态为**合并写**（标脏后由 flusher 周期落盘）；需要立即持久化其它状态的调用方
// 自行调用 `p.store.Flush()`。
func (p *Pool) Commit(e Entry) error {
	if p.rebuilding.Load() {
		return ErrRebuilding
	}
	if !validState(e.State) {
		return fmt.Errorf("%w: %q", ErrInvalidState, e.State)
	}
	if err := e.Ref().Validate(); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidRef, err)
	}
	return p.commitEntry(e, 0)
}

// PurgePrefix 在**单个 p.mu 临界区**内完成「统计匹配项 → awaiting_upload 守卫 → 摘除记录」
// （运维清空的原子实现）。
//
// 为什么必须原子：`awaiting_upload` 的检查与摘除若分属两个临界区，并发写穿可在其间提交新的
// `awaiting_upload` —— 预检看不到它，却会被随后的摘除删掉（`force=false` 静默丢弃唯一副本）。
//
// 语义：
//   - 池已关闭 ⇒ ErrPoolClosed；重建进行中 ⇒ ErrRebuilding（与其它变更入口一致）；
//   - 按**路径段边界前缀**匹配：命中 `prefix` 本身**及其整棵子树**（`a` 命中 `a` 与
//     `a/b`），但不误伤同级相似名（`a` 不命中 `ab`）；prefix 为空 = 整卷；
//   - 命中范围内存在 awaiting_upload 且 force=false ⇒ 返回 ErrAwaitingUploadPending + localOnly，
//     **不删除任何条目**（removed/bytes 均为 0）；
//   - 否则连同 awaiting_upload 一起摘除（force=true 的唯一入口），removed/bytes/localOnly 都是
//     **同一快照**的统计（不存在「预检与实际移除不一致」）。
//
// 记账与物理删除：记录在锁内摘除并释放记账（`accounted` + `syncUsageLocked`），物理文件
// 删除与状态库落盘在锁外执行（与 InvalidatePrefix 同口径）；删除失败汇总返回，但记录已摘除。
func (p *Pool) PurgePrefix(volume, prefix string, force bool) (removed int, bytes int64, localOnly int, err error) {
	if p == nil {
		return 0, 0, 0, ErrPoolClosed
	}
	if p.rebuilding.Load() {
		return 0, 0, 0, ErrRebuilding
	}
	match := prefixMatcher(prefix)
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return 0, 0, 0, ErrPoolClosed
	}
	if p.rebuilding.Load() {
		// 纵深防御：兜住「入口检查后、摘除前刚好开始重建」的窗口。
		p.mu.Unlock()
		return 0, 0, 0, ErrRebuilding
	}
	matched, localOnly := p.purgeMatchesLocked(volume, match)
	if localOnly > 0 && !force {
		// **同一临界区内**判定：期间没有写入能提交新的 awaiting_upload（否则预热看不到却会被删）。
		p.mu.Unlock()
		return 0, 0, localOnly, ErrAwaitingUploadPending
	}
	// **先删数据文件、最后摘状态记录**；删除在锁外执行，期间 deleting 栅栏让读路径
	// fail-open 回源，不长期持池锁。
	p.mu.Unlock()
	var errs []error
	removed, bytes, derr := p.removeMatchedDataFirst(matched)
	if derr != nil {
		errs = append(errs, derr)
	}

	if ferr := p.store.Flush(); ferr != nil {
		errs = append(errs, ferr)
	}
	return removed, bytes, localOnly, errors.Join(errs...)
}

// removeMatchedDataFirst 是**不长期持池锁**的数据优先删除：先标记 deleting 栅栏，
// 锁外删物理文件，再回锁内仅摘「仍与快照一致」的记录。
//
// 为什么需要 deleting：删除期间状态记录仍在（供失败恢复/并发写比较），读路径必须
// fail-open 回源，不能命中正在被删的旧文件。
func (p *Pool) removeMatchedDataFirst(matched []Entry) (removed int, bytes int64, err error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return 0, 0, ErrPoolClosed
	}
	if p.rebuilding.Load() {
		p.mu.Unlock()
		return 0, 0, ErrRebuilding
	}
	if p.deleting == nil {
		p.deleting = make(map[affinityKey]struct{}, len(matched))
	}
	for _, e := range matched {
		p.deleting[pinKey(e.Ref())] = struct{}{}
	}
	p.mu.Unlock()

	failed, errs := p.deleteMatchedFiles(matched)

	p.mu.Lock()
	if p.closed || p.rebuilding.Load() {
		for _, e := range matched {
			delete(p.deleting, pinKey(e.Ref()))
		}
		p.mu.Unlock()
		return 0, 0, errors.Join(append(errs, ErrPoolClosed)...)
	}
	removed, bytes, removedEntries := p.detachUnchangedLocked(matched, failed)
	for idx := range p.roots {
		p.syncUsageLocked(idx)
	}
	p.unbindGoneFilesLocked(removedEntries)
	p.mu.Unlock()
	return removed, bytes, errors.Join(errs...)
}

// deleteMatchedFiles 在池锁外删除物理文件，返回失败集合与错误。
func (p *Pool) deleteMatchedFiles(matched []Entry) (map[EntryRef]struct{}, []error) {
	var errs []error
	failed := make(map[EntryRef]struct{})
	for _, e := range matched {
		if rerr := p.removeEntryFile(e); rerr != nil {
			errs = append(errs, rerr)
			failed[e.Ref()] = struct{}{}
		}
	}
	return failed, errs
}

// detachUnchangedLocked 仅摘「仍与快照一致」的记录并清 deleting（调用方持 p.mu）。
func (p *Pool) detachUnchangedLocked(matched []Entry, failed map[EntryRef]struct{}) (int, int64, []Entry) {
	removedEntries := make([]Entry, 0, len(matched))
	var removed int
	var bytes int64
	for _, e := range matched {
		key := pinKey(e.Ref())
		if _, bad := failed[e.Ref()]; bad {
			delete(p.deleting, key)
			continue
		}
		if cur, ok := p.store.Get(e.Ref()); ok && sameEntrySnapshot(cur, e) {
			p.store.Delete(e.Ref())
			p.accounted[e.Storage] -= nonNegative(e.Size)
			removedEntries = append(removedEntries, e)
			bytes += nonNegative(e.Size)
			removed++
		}
		delete(p.deleting, key)
	}
	return removed, bytes, removedEntries
}

// sameEntrySnapshot 报告记录在删除窗口内是否**完全未被改写**（含 ETag/Part/恢复标记）。
// sameEntryRecord 只覆盖核对/补传字段；失效删除必须更严格，避免误摘并发写回的新记录。
func sameEntrySnapshot(cur, seen Entry) bool {
	if !sameEntryRecord(cur, seen) || cur.ETag != seen.ETag || cur.RemoteExisted != seen.RemoteExisted ||
		cur.LegacyPath != seen.LegacyPath || cur.MissingRounds != seen.MissingRounds || cur.StaleRounds != seen.StaleRounds {
		return false
	}
	if (cur.Part == nil) != (seen.Part == nil) {
		return false
	}
	if cur.Part != nil && *cur.Part != *seen.Part {
		return false
	}
	return true
}

// detachMatchedDataFirstLocked **先删物理文件、最后摘状态记录**（用户 2026-12-08 裁定）。
// 仅对删除成功的条目摘记录；失败条目保留（可重试），错误汇总返回。调用方持 p.mu。
func (p *Pool) detachMatchedDataFirstLocked(matched []Entry) (int, int64, error) {
	var errs []error
	failed := make(map[EntryRef]struct{})
	for _, e := range matched {
		if rerr := p.removeEntryFile(e); rerr != nil {
			errs = append(errs, rerr)
			failed[e.Ref()] = struct{}{}
		}
	}
	succeeded := matched
	if len(failed) > 0 {
		succeeded = make([]Entry, 0, len(matched))
		for _, e := range matched {
			if _, bad := failed[e.Ref()]; !bad {
				succeeded = append(succeeded, e)
			}
		}
	}
	removed, bytes := p.detachPurgedLocked(succeeded)
	return removed, bytes, errors.Join(errs...)
}

// purgeMatchesLocked 从状态库筛出 volume+prefix 命中的条目并统计 awaiting_upload 条数。
// 调用方须持有 p.mu（与守卫/摘除同临界区）。
//
// 用 Store.Range（不排序、不构造键）而不是 Snapshot：它是「运维清空」的入口，热路径
// 不应为一次清空付出全表克隆 + 排序的锁内代价（P0-2）。
func (p *Pool) purgeMatchesLocked(volume string, match func(Entry) bool) ([]Entry, int) {
	matched := make([]Entry, 0)
	localOnly := 0
	p.store.Range(func(e Entry) bool {
		if e.Volume != volume || !match(e) {
			return true
		}
		matched = append(matched, e)
		if e.State == StateAwaitingUpload {
			localOnly++
		}
		return true
	})
	sort.Slice(matched, func(i, j int) bool { return matched[i].Ref().key() < matched[j].Ref().key() })
	return matched, localOnly
}

// detachPurgedLocked 在锁内摘除快照条目并释放记账，返回摘除条数与字节数。
//
// 以**调用方在同一临界区取得的快照**为准（只删快照内条目）：快照之后被并发写穿替换/新增的
// 同路径条目不在其中。物理删除由调用方在锁外执行。调用方须持有 p.mu。
func (p *Pool) detachPurgedLocked(matched []Entry) (int, int64) {
	var removed int
	var bytes int64
	touched := make(map[int]struct{}, len(p.roots))
	for _, e := range matched {
		p.store.Delete(e.Ref())
		size := nonNegative(e.Size)
		bytes += size
		removed++
		if _, known := p.roots[e.Storage]; known {
			p.accounted[e.Storage] -= size
			touched[e.Storage] = struct{}{}
		}
	}
	for idx := range touched {
		p.syncUsageLocked(idx)
	}
	p.unbindGoneFilesLocked(matched)
	return removed, bytes
}

// InvalidatePrefix 失效某卷内路径前缀命中的**全部条目**（完整条目与所有部分条目）。
//
// 前缀匹配按**路径段边界**（path == prefix 或以 prefix+"/" 开头）：命中该对象本身与
// 其整棵子树（`o/user/a` 命中 `o/user/a` 与 `o/user/a/b`），但不误伤同级相似名
// `o/user/ab`；prefix 为空表示该卷全部条目。**先删数据文件、最后摘状态记录**；
// 物理删除失败时保留记录并返回错误（可重试）。重建进行中返回 ErrRebuilding（不得与
// 整盘扫描的删除/对账并发）。
//
// 与 InvalidateCleanPrefix 的分工：本方法连 `awaiting_upload` 一并清（整卷删除/显式清空等
// **放弃本地副本**的场景），`CachedFS.Delete` 用 InvalidateCleanPrefix 保护待补传数据。
func (p *Pool) InvalidatePrefix(volume, pathPrefix string) error {
	if p.rebuilding.Load() {
		return ErrRebuilding
	}
	match := prefixMatcher(pathPrefix)
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return ErrPoolClosed
	}
	if p.rebuilding.Load() {
		p.mu.Unlock()
		return ErrRebuilding
	}
	matched, _ := p.purgeMatchesLocked(volume, match)
	// 显式/强制前缀失效走**先删数据文件、最后摘状态记录**；锁外删除 + deleting 栅栏，
	// 避免大范围清空长期阻塞缓存读写。
	p.mu.Unlock()
	_, _, derr := p.removeMatchedDataFirst(matched)
	var errs []error
	if derr != nil {
		errs = append(errs, derr)
	}
	if ferr := p.store.Flush(); ferr != nil {
		errs = append(errs, ferr)
	}
	return errors.Join(errs...)
}

// InvalidateCleanPrefix 失效前缀命中的 clean/unverified 条目，**保留 awaiting_upload**，
// 返回被移除的条目数。
//
// 为什么保留 awaiting_upload：它的数据尚未上传远端，是**唯一的本地副本**；调用方（如
// pkg/transfer 的写失败自清）会把 `Delete` 当作失败清理手段，若在这里连带删除 awaiting_upload，
// 唯一副本就被抹掉（数据丢失）。awaiting_upload 只能由补传成功（转 clean）或用户显式
// force purge（InvalidatePrefix / 整卷删除）处置。
//
// 删除顺序与其它显式/单条失效同口径：**先删数据文件、最后摘状态记录**；失败条目保留可重试。
// 删除期间不持池锁：先标记 `deleting` 栅栏（读路径 fail-open 回源），锁外删文件，
// 回锁内只摘仍与快照一致的记录（并发写回的新记录保留）。
func (p *Pool) InvalidateCleanPrefix(volume, pathPrefix string) (int, error) {
	if p.rebuilding.Load() {
		return 0, ErrRebuilding
	}
	match := prefixMatcher(pathPrefix)
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return 0, ErrPoolClosed
	}
	if p.rebuilding.Load() {
		p.mu.Unlock()
		return 0, ErrRebuilding
	}
	matched, _ := p.purgeMatchesLocked(volume, match)
	clean := matched[:0]
	for _, e := range matched {
		if e.State != StateAwaitingUpload {
			clean = append(clean, e)
		}
	}
	// 热失效也走**先删数据文件、最后摘状态记录**；锁外删除 + deleting 栅栏，
	// 读路径在窗口内 fail-open 回源，不长期持池锁。
	p.mu.Unlock()
	removed, _, derr := p.removeMatchedDataFirst(clean)
	var errs []error
	if derr != nil {
		errs = append(errs, derr)
	}
	if ferr := p.store.Flush(); ferr != nil {
		errs = append(errs, ferr)
	}
	return removed, errors.Join(errs...)
}

// InvalidateObject 精确失效某卷内**单个远端对象**的全部条目（整文件 + 全部窗口部分条目，
// **含 awaiting_upload**），不影响同前缀下的其它路径（`o/user/a` 与 `o/user/a/b` 是不同对象），
// 返回被移除的条目数。
//
// 用于「远端内容已不由本层写入决定/已被替换」且必须连 `awaiting_upload` 一起清的场合：
// `WriteIfAbsent` 返回「已存在」（本次字节被远端拒绝）与写穿远端成功但本地不完整。
func (p *Pool) InvalidateObject(volume, path string) (int, error) {
	target := strings.Trim(path, "/")
	// 单对象失效走**先删数据文件、最后摘状态记录**（与 DeleteEntry/PurgePrefix 同口径）；
	// 范围限定单个对象（条目数有限），持锁完成删除可避免状态先清后文件残留的孤儿方向。
	if p.rebuilding.Load() {
		return 0, ErrRebuilding
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return 0, ErrPoolClosed
	}
	if p.rebuilding.Load() {
		p.mu.Unlock()
		return 0, ErrRebuilding
	}
	matched := make([]Entry, 0, 2)
	p.store.Range(func(e Entry) bool {
		if e.Volume == volume && e.Path == target {
			matched = append(matched, e)
		}
		return true
	})
	removed, _, derr := p.detachMatchedDataFirstLocked(matched)
	p.mu.Unlock()
	if derr != nil {
		return removed, derr
	}
	if ferr := p.store.Flush(); ferr != nil {
		return removed, ferr
	}
	return removed, nil
}

// prefixMatcher 返回「path 命中路径段边界前缀 prefix」的谓词（prefix 为空表示全部命中）。
func prefixMatcher(prefix string) func(Entry) bool {
	prefix = strings.Trim(prefix, "/")
	return func(e Entry) bool { return PathHasPrefix(e.Path, prefix) }
}

// keyCountForPath 返回某卷内**单个远端对象**的条目数（整文件 + 全部窗口部分条目，O(1)）。
//
// 供「写面失效前的快路径判空」使用：直传路径在没有该对象任何条目时无需付出一次
// O(条目数) 的状态库前缀遍历（池打满时会每次上传都走直传）。
func (p *Pool) keyCountForPath(volume, path string) int {
	if p == nil || p.store == nil {
		return 0
	}
	return p.store.KeyCountForFile(ownerOf(path), volume, path)
}

// removeEntryFile 删除条目的物理文件（不存在视为成功；未知盘跳过）。
//
// **复用淘汰路径的删除前复核**（`removeEvictedFile`：普通文件 + size + mtime 三段）：
// 清空/失效是「先摘记录、再删文件」的两段式，期间并发写穿可能已把同路径 transcode 成
// 新文件；无条件 Remove 会删掉刚转正的新副本（记录已不在，等于永久丢一份内容）。复核
// 不符即跳过（新副本随后由读路径/重建重新登记）。
func (p *Pool) removeEntryFile(e Entry) error {
	root, ok := p.roots[e.Storage]
	if !ok {
		return nil
	}
	return removeEvictedFile(evictedFileFromEntry(root, e))
}

// Close 停止接受新写入、落盘状态库并关闭全部盘根句柄（幂等）。在途写句柄由调用方负责
// Abort/Commit。pin 表在关闭时整体清空（兜底：引用计数泄漏不得让条目在池关闭后仍被钉住）。
// 后台核对 worker（若在运行）在关闭时一并停止并等待其退出（不让 goroutine 泄漏到进程退出）。
//
// 句柄必须关闭：不依赖 os.Root 的 GC 最终化时机（回收时机不确定），残留的目录 fd 会让
// Windows 的 t.TempDir 清理失败（参考 pkg/files/dirs_test.go 的踩坑记录）。
// 关闭后经句柄的 IO 返回 os.ErrClosed（干净错误，不 panic）。
func (p *Pool) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	p.pins = nil
	verify := p.verify
	p.verify = nil
	flusher := p.flusher
	p.flusher = nil
	p.mu.Unlock()
	if verify != nil {
		verify.Stop()
	}
	if flusher != nil {
		flusher.stop()
	}
	var errs []error
	if ferr := p.store.Flush(); ferr != nil {
		errs = append(errs, ferr)
	}
	errs = append(errs, closeCacheRoots(p.roots))
	return errors.Join(errs...)
}

// pickStorageLocked 为 ref 选择落盘盘：优先文件亲和（同一 owner/volume/path 的
// 完整与部分条目固定在首次分配的盘），其次该 ref 或同文件既有条目所在盘，最后
// 才走选盘器分配并绑定亲和。调用方须持有 p.mu。
func (p *Pool) pickStorageLocked(ref EntryRef, size int64) (int, error) {
	idx, ok, err := p.boundStorageLocked(ref)
	if err != nil {
		return 0, err
	}
	if ok {
		return idx, nil
	}
	picked, err := p.sel.Pick(size)
	if err != nil {
		return 0, err
	}
	if berr := p.sel.Bind(ref, picked.Index); berr != nil {
		return 0, berr
	}
	return picked.Index, nil
}

// boundStorageLocked 返回已绑定的盘（文件亲和），或同 ref / 同文件既有条目所在盘。
// 返回 ok=false 表示需要走选盘器分配。
func (p *Pool) boundStorageLocked(ref EntryRef) (idx int, ok bool, err error) {
	if affinity, bound := p.sel.Affinity(ref); bound {
		if affinity.Unavailable {
			// 已绑定盘不可用：本次不缓存（fail-open），不静默漂移到别的盘
			// （否则破坏成组淘汰/成组失效的前提）。
			return 0, true, ErrNoStorage
		}
		if _, known := p.roots[affinity.Index]; known {
			return affinity.Index, true, nil
		}
	}
	if idx, known := p.knownStorageOf(ref); known {
		_ = p.sel.Bind(ref, idx)
		return idx, true, nil
	}
	if ref.Part != nil {
		if idx, known := p.knownStorageOf(wholeRef(ref)); known {
			_ = p.sel.Bind(ref, idx)
			return idx, true, nil
		}
	}
	return 0, false, nil
}

// knownStorageOf 返回 ref 已有记录所在的、池内仍存在的盘索引。
func (p *Pool) knownStorageOf(ref EntryRef) (int, bool) {
	prev, ok := p.store.Get(ref)
	if !ok {
		return 0, false
	}
	if _, known := p.roots[prev.Storage]; !known {
		return 0, false
	}
	return prev.Storage, true
}

// wholeRef 返回同一文件的完整条目身份。
func wholeRef(ref EntryRef) EntryRef {
	return EntryRef{Owner: ref.Owner, Volume: ref.Volume, Path: ref.Path}
}

// releaseReservation 释放在途预留（幂等；未知 ID 为空操作）。
func (p *Pool) releaseReservation(resID uint64) {
	if resID == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	res, ok := p.pending[resID]
	if !ok {
		return
	}
	delete(p.pending, resID)
	p.accounted[res.storage] -= res.size
	p.syncUsageLocked(res.storage)
}

// commitEntry 把条目写入状态库并更新记账。落盘按状态分流：
//   - `awaiting_upload` **同步落盘**：它是远端写入失败后的唯一本地副本，若只标脏等合并 worker，
//     进程在合并周期（30s）内崩溃 ⇒ 快照无该记录 ⇒ 重启重建登记为 `unverified(Rebuilt)` ⇒
//     核对 salvage 后仍带 `Rebuilt` ⇒ 幽灵保护跳过 ⇒ 唯一副本永不补传。该路径低频
//     （仅远端失败时），不影响读回填/写穿成功的热路径收益；
//   - 其余状态仍只标脏，由 flusher 周期合并落盘（同一 tick 内的多次变更合并为一次整库写）；
//     进程退出点由 Pool.Close、运维入口由 PurgePrefix 等自行同步 Flush。
//
// resID 非零表示该条目来自一次 BeginWrite 预留：先释放预留再按新大小入账；
// 无论成功与否都消费该预留，避免 Abort/Commit 竞态导致重复释放。
func (p *Pool) commitEntry(e Entry, resID uint64) error {
	ref := e.Ref()
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		p.releaseReservation(resID)
		return ErrPoolClosed
	}
	if p.rebuilding.Load() {
		// 纵深防御：调用方已在入口拒绝，这里兜住「检查后、入账前刚好开始重建」的窗口。
		p.mu.Unlock()
		p.releaseReservation(resID)
		return ErrRebuilding
	}
	if _, known := p.roots[e.Storage]; !known {
		p.mu.Unlock()
		p.releaseReservation(resID)
		return fmt.Errorf("cache: 条目存储盘 %d 不在池中", e.Storage)
	}
	if resID != 0 {
		if res, ok := p.pending[resID]; ok {
			delete(p.pending, resID)
			p.accounted[res.storage] -= res.size
			p.syncUsageLocked(res.storage)
		}
	}
	// **先写状态库、成功后再调整记账**（I4）：旧实现先 `accounted += e.Size` 再 Put，Put
	// 失败时记账已含该条目而状态库没有 ⇒ 选盘水位被永久虚高占用、`accounted` 之和与快照
	// 之和长期不一致（直到重启重建）。这里按「新大小 - 旧大小」增量更新，Put 失败直接返回
	// 且不动 accounted（预留已在上面释放，无需回滚）。
	prev, hadPrev := p.store.Get(ref)
	if err := p.putEntryLocked(e); err != nil {
		p.mu.Unlock()
		return fmt.Errorf("cache: 写入状态库: %w", err)
	}
	touched := map[int]struct{}{e.Storage: {}}
	if hadPrev {
		if _, known := p.roots[prev.Storage]; known {
			p.accounted[prev.Storage] -= nonNegative(prev.Size)
			touched[prev.Storage] = struct{}{}
		}
	}
	p.accounted[e.Storage] += nonNegative(e.Size)
	for idx := range touched {
		p.syncUsageLocked(idx)
	}
	flushNow := e.State == StateAwaitingUpload
	p.mu.Unlock()
	// 锁外做物理 I/O（见 doc：awaiting_upload 是唯一本地副本，不能等合并 worker）。
	if flushNow {
		if ferr := p.store.Flush(); ferr != nil {
			return fmt.Errorf("cache: 落盘 awaiting_upload 状态: %w", ferr)
		}
	}
	return nil
}

// putEntryLocked 经注入点写状态库（生产恒为 store.Put）。调用方须持有 p.mu。
func (p *Pool) putEntryLocked(e Entry) error {
	if p.commitPutFn != nil {
		return p.commitPutFn(e)
	}
	return p.store.Put(e)
}

// syncUsageLocked 把某盘当前记账与实际可用字节回填给选盘器。调用方须持有 p.mu。
func (p *Pool) syncUsageLocked(idx int) {
	if _, known := p.roots[idx]; !known {
		return
	}
	used := max(p.accounted[idx], 0)
	_ = p.sel.SetUsage(idx, used, p.available[idx])
}
