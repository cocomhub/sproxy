// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 重建对账（分类/解析/记录匹配/用量重算）（rebuild.go 拆分，2026-12，纯搬移）。
package cache

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/pkg/storage"
)

// pauseRebuild 在批间让出调度；配置了 RebuildPause 时停顿该时长（启动限速）。
func (p *Pool) pauseRebuild() {
	if p.cfg.RebuildPause > 0 {
		time.Sleep(p.cfg.RebuildPause)
		return
	}
	runtime.Gosched()
}

// ancestorsRegular 复核 rel 的全部祖先段（末段除外）都是**真实目录**（经盘根句柄 Lstat，
// 不跟随符号链接）。纵深防御：遍历本身只下探真实目录，这里兜住「读到目录项后、复核末段前
// 祖先段被换成符号链接」的窗口——绝不把经链接到达的内容登记成缓存条目。
func (p *Pool) ancestorsRegular(idx int, segs []string) bool {
	root, ok := p.roots[idx]
	if !ok {
		return false
	}
	cur := "."
	for _, seg := range segs[:len(segs)-1] {
		cur = joinRootRel(cur, seg)
		info, err := root.h.Lstat(cur)
		if err != nil || !info.IsDir() {
			return false
		}
	}
	return true
}

// classifyRebuildFile 把单个物理文件分流为：中间文件（删除）、部分条目、完整条目、
// 或跳过并计数。rel 是相对盘根的 "/" 分隔路径（来自盘根句柄的遍历）。
//
// **布局 v1（卷名为首段）**：完整条目首段 = 卷名（须在 known 集合内且为安全段名），余段
// = Path；部分条目 `<partsNamespace>/<卷名>/<Path>.W...`。旧布局（无卷名段）的文件在本轮
// 迁移后**不应再出现**；若仍出现（迁移保留的 awaiting_upload 旧文件已由 claimed 跳过，其它则
// 属于无法归属的孤儿）按既有口径删除。
func (p *Pool) classifyRebuildFile(idx int, rel string, known, claimed map[string]struct{}, preserveUnknown bool, seen map[string]diskEntry, st *rebuildStats) {
	segs := strings.Split(rel, "/")
	if isStagingNamespaceRel(rel) {
		p.removeStagingLeftover(idx, rel, st)
		return
	}
	if _, isClaimed := claimed[rel]; isClaimed {
		// 迁移时 rename 失败而特意保留的 awaiting_upload 旧文件：不登记、不删除。
		return
	}
	ref, ok := p.parseRebuiltRef(idx, rel, segs, known, preserveUnknown, st)
	if !ok {
		return
	}
	if !p.ancestorsRegular(idx, segs) {
		st.skippedInvalid++
		return
	}
	// 末段是否为普通文件由盘根句柄 Lstat 确认（不跟随符号链接，也不经 path 解析）。
	info, err := p.roots[idx].h.Lstat(filepath.FromSlash(rel))
	if err != nil || !info.Mode().IsRegular() {
		st.skippedInvalid++
		return
	}
	ref.Owner = ownerOf(ref.Path)
	if err := ref.Validate(); err != nil {
		st.skippedInvalid++
		return
	}
	key := ref.key()
	if _, dup := seen[key]; dup {
		st.duplicates++
		return
	}
	seen[key] = diskEntry{ref: ref, storage: idx, size: info.Size(), mtime: info.ModTime().UnixNano()}
}

// parseRebuiltRef 由物理名解析出条目身份；ok=false 表示该文件已被分流（跳过/删除/不可解析），
// 调用方直接返回。无法归属的旧布局残留按 preserveUnknown 决定保留或删除。
func (p *Pool) parseRebuiltRef(idx int, rel string, segs []string, known map[string]struct{}, preserveUnknown bool, st *rebuildStats) (EntryRef, bool) {
	if len(segs) > 1 && strings.EqualFold(segs[0], partsNamespace) {
		ref, ok := parsePartLocalName(rel, known)
		if !ok {
			st.skippedUnparsed++
			return EntryRef{}, false
		}
		return ref, true
	}
	ref, ok := parseWholeLocalName(rel, known)
	if ok {
		return ref, true
	}
	// 旧布局残留/无法归属。保留前缀段（`.sproxy-*`）属于**不可安全落盘**的身份，
	// 与历史口径一致：跳过并原样保留（不按孤儿删除，避免误删内部/外部文件）。
	if hasAnyReservedSegment(segs) {
		st.skippedInvalid++
		return EntryRef{}, false
	}
	if !validRebuiltPath(rel) || !p.ancestorsRegular(idx, segs) {
		st.skippedInvalid++
		return EntryRef{}, false
	}
	st.skippedNoVolume++
	if preserveUnknown {
		// 布局不可判定：保留原样（可能是新布局的用户卷文件或旧布局待迁移文件）。
		return EntryRef{}, false
	}
	// 缓存盘根是**配置校验过的专有目录**（只为缓存服务），无法归属的普通文件既不会被登记、
	// 也不会被补传/淘汰引用 ⇒ 留着只会永久占盘（孤儿）。
	p.removeUnattributable(idx, rel, st)
	return EntryRef{}, false
}

// removeUnattributable 删除「名字合法但无法归属到任何已声明卷」的普通文件（孤儿清理）。
//
// 调用方已确认：路径合法（validRebuiltPath + ancestorsRegular）、末段是普通文件、
// 不在 staging/parts 命名空间内。删除前再经盘根句柄 Lstat 复核一次「仍是普通文件」
// （非普通文件/瞬时错误一律保留并计数告警，方向安全）。删除失败汇总进 softErrs。
func (p *Pool) removeUnattributable(idx int, rel string, st *rebuildStats) {
	root, ok := p.roots[idx]
	if !ok {
		return
	}
	info, err := root.h.Lstat(filepath.FromSlash(rel))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			st.softErrs = append(st.softErrs, fmt.Errorf("cache: 重建检查孤儿文件 %q: %w", root.abs(rel), err))
		}
		return
	}
	if !info.Mode().IsRegular() {
		return
	}
	if rerr := root.h.Remove(filepath.FromSlash(rel)); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
		st.softErrs = append(st.softErrs, fmt.Errorf("cache: 重建删除孤儿文件 %q: %w", root.abs(rel), rerr))
		return
	}
	st.noVolumeRemoved++
}

// removeStagingLeftover 删除缓存自有的 write-transaction 中间文件。
//
// 判据见 `isStagingLocalName`（与 staging 提供者的路径形态**同一实现**）；此处再经盘根
// 句柄 Lstat 确认是普通文件后删除（符号链接、目录等一律不删）。nonce 段**不校验**——
// 重建只关心「它不是完整条目」，多删一个半成品不会造成数据损失。不满足判据的内容留在
// 原处并计数。
func (p *Pool) removeStagingLeftover(idx int, rel string, st *rebuildStats) {
	if !isStagingLocalName(rel) {
		st.skippedUnparsed++
		return
	}
	root, ok := p.roots[idx]
	if !ok {
		return
	}
	info, err := root.h.Lstat(filepath.FromSlash(rel))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			st.softErrs = append(st.softErrs, fmt.Errorf("cache: 重建检查中间文件 %q: %w", root.abs(rel), err))
		}
		return
	}
	if !info.Mode().IsRegular() {
		// 符号链接/目录等一律不删（它们不是本层创建的中间文件）。
		return
	}
	if rerr := root.h.Remove(filepath.FromSlash(rel)); rerr != nil {
		if !errors.Is(rerr, fs.ErrNotExist) {
			st.softErrs = append(st.softErrs, fmt.Errorf("cache: 重建删除中间文件 %q: %w", root.abs(rel), rerr))
			return
		}
	}
	// 启动重建清理残留中间文件后，同样清空其父目录链（否则每次崩溃都留一批空壳）。
	root.pruneEmptyParents(filepath.ToSlash(rel))
	st.stagingRemoved++
}

// reconcileRebuild 用盘上事实对账状态库：保留一致的记录、改写不一致的、移除幽灵记录、
// 登记新发现的物理文件，最后落盘快照。
func (p *Pool) reconcileRebuild(seen map[string]diskEntry, scanned map[int]bool, st *rebuildStats) error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return ErrPoolClosed
	}
	now := time.Now().Unix()
	putErrs := p.reconcileRecordsLocked(seen, scanned, now, st)
	putErrs = append(putErrs, p.registerNewLocked(seen, now, st)...)
	p.mu.Unlock()

	if len(putErrs) > 0 {
		return fmt.Errorf("cache: 重建写入状态库: %w", errors.Join(putErrs...))
	}
	if st.lostAwaitingUpload > 0 {
		slog.Warn("缓存重建发现 awaiting_upload 的本地数据已不存在，记录已移除（补传无从谈起）",
			"count", st.lostAwaitingUpload, "state_path", p.store.path)
	}
	if err := p.store.Flush(); err != nil {
		return fmt.Errorf("cache: 重建落盘状态库: %w", err)
	}
	return nil
}

// reconcileRecordsLocked 逐条对账既有记录，并从 seen 中消费掉已匹配的物理文件。
// 调用方须持有 p.mu；返回写状态库失败的条目错误（汇总上报，不中断其余条目的对账）。
func (p *Pool) reconcileRecordsLocked(seen map[string]diskEntry, scanned map[int]bool, now int64, st *rebuildStats) []error {
	var putErrs []error
	for _, e := range p.store.Snapshot() {
		key := e.Ref().key()
		found, ok := seen[key]
		if !ok {
			p.reconcileMissingRecordLocked(e, scanned, st)
			continue
		}
		delete(seen, key)
		if recordMatchesDisk(e, found) {
			st.retained++
			continue
		}
		// 记录与物理事实不一致（大小变了或换了盘）：以物理为准重建为 unverified，
		// 不得沿用旧状态（旧 clean 已不可信）。
		st.replaced++
		if perr := p.store.Put(rebuiltEntry(found, now)); perr != nil {
			putErrs = append(putErrs, perr)
		}
	}
	return putErrs
}

// reconcileMissingRecordLocked 处理「状态库有记录、盘上未扫描到」：保留无法判定的记录，
// 删除可自愈的幽灵记录。调用方须持有 p.mu。
func (p *Pool) reconcileMissingRecordLocked(e Entry, scanned map[int]bool, st *rebuildStats) {
	if e.LegacyPath {
		// 旧布局文件被迁移失败而保留：盘上扫描（claimed 跳过）不产生 found，
		// 但记录与文件都在，必须原样保留，绝不能按「物理缺失」删除唯一副本。
		st.retained++
		return
	}
	if p.retainUnjudgeableLocked(e, scanned) {
		st.retained++
		return
	}
	p.store.Delete(e.Ref())
	st.removed++
	if e.State == StateAwaitingUpload {
		st.lostAwaitingUpload++
	}
}

// recordMatchesDisk 报告既有记录与盘上事实是否一致到「可以信任原状态」的程度。
//
// 判据是盘索引、大小与 mtime（纳秒）：任一不符都说明文件被外部改动或换过盘，原状态
// （尤其 clean）已不可信 ⇒ 调用方改写为 unverified。记录 mtime 为 0（旧快照/外部写入）
// 时没有可比对的证据，只按盘索引与大小判定，避免无证据的降级。
func recordMatchesDisk(e Entry, found diskEntry) bool {
	if e.Storage != found.storage || nonNegative(e.Size) != found.size {
		return false
	}
	return e.MTime == 0 || e.MTime == found.mtime
}

// retainUnjudgeableLocked 报告该记录是否属于「无法判定真伪、必须原样保留」：所在盘不在
// 池中，或该盘根目本轮未被成功扫描（未挂载/不可读）——此时物理文件可能仍在，删除记录会
// 丢失用户数据线索。调用方须持有 p.mu。
func (p *Pool) retainUnjudgeableLocked(e Entry, scanned map[int]bool) bool {
	if _, live := p.roots[e.Storage]; !live {
		return true
	}
	return !scanned[e.Storage]
}

// registerNewLocked 把未被任何记录匹配的盘上文件登记为新条目（unverified）。
// 调用方须持有 p.mu。
func (p *Pool) registerNewLocked(seen map[string]diskEntry, now int64, st *rebuildStats) []error {
	var putErrs []error
	for _, found := range seen {
		st.added++
		if perr := p.store.Put(rebuiltEntry(found, now)); perr != nil {
			putErrs = append(putErrs, perr)
		}
	}
	return putErrs
}

// rebuiltEntry 把盘上事实转成条目：**一律 unverified**（远端核对后才可升 clean）。
func rebuiltEntry(found diskEntry, now int64) Entry {
	e := Entry{
		Owner:    found.ref.Owner,
		Volume:   found.ref.Volume,
		Path:     found.ref.Path,
		Size:     found.size,
		MTime:    found.mtime,
		State:    StateUnverified,
		Storage:  found.storage,
		AccessAt: now,
		Rebuilt:  true,
	}
	if found.ref.Part != nil {
		part := *found.ref.Part
		e.Part = &part
	}
	return e
}

// recountUsage 用与盘对齐后的状态库重算每盘已用字节（**加上在途预留**），并回填选盘器。
//
// 这是任务 6 记账种子的修正口：种子按「状态库记录」累加，记录存在而文件缺失时会高估；
// 重建已把幽灵记录移除、把新文件登记入账，因此此处按最终记录汇总即为物理真值。
// `accounted` 的语义含在途预留，故重算必须把 `pending` 一并加回——否则重建期间存在的
// 预留会被抹掉，选盘器看到的 Used 偏小，随后同一块盘被超卖。
func (p *Pool) recountUsage() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for idx := range p.accounted {
		p.accounted[idx] = 0
	}
	for _, e := range p.store.Snapshot() {
		if _, ok := p.roots[e.Storage]; ok {
			p.accounted[e.Storage] += nonNegative(e.Size)
		}
	}
	for _, res := range p.pending {
		if _, ok := p.roots[res.storage]; ok {
			p.accounted[res.storage] += nonNegative(res.size)
		}
	}
	for idx := range p.roots {
		p.syncUsageLocked(idx)
	}
}

// logRebuild 输出重建摘要（缓存是加速层：盘级问题只告警，不升级为启动失败）。
func (p *Pool) logRebuild(st *rebuildStats) {
	slog.Info("缓存启动重建完成",
		"disks", st.disks, "skipped_disks", st.skippedDisks,
		"staging_removed", st.stagingRemoved, "state_temps_removed", st.stateTempsRemoved,
		"empty_dirs_pruned", st.emptyDirsPruned,
		"retained", st.retained, "added", st.added, "replaced", st.replaced, "removed", st.removed,
		"lost_awaiting_upload", st.lostAwaitingUpload, "skipped_unparsed", st.skippedUnparsed,
		"skipped_invalid", st.skippedInvalid, "skipped_no_volume", st.skippedNoVolume,
		"no_volume_removed", st.noVolumeRemoved,
		"migrated", st.migrated, "migrated_awaiting_upload", st.migratedAwaitingUpload,
		"migrate_kept", st.migrateKept, "migrate_dropped", st.migrateDropped,
		"duplicates", st.duplicates,
		"walk_errors", st.walkErrors, "soft_errors", len(st.softErrs),
		"state_path", p.store.path)
	if st.migrateKept > 0 {
		slog.Warn("旧布局迁移有 awaiting_upload 条目 rename 失败，已保留旧文件并标记 LegacyPath（读/补传双路径兜底）",
			"kept", st.migrateKept, "state_path", p.store.path)
	}
	if st.noVolumeRemoved > 0 {
		slog.Warn("缓存重建删除了无法归属到任何已声明卷的孤儿文件（缓存盘根是专有目录）",
			"removed", st.noVolumeRemoved, "declared_volumes", len(p.cfg.Volumes),
			"state_path", p.store.path)
	}
	if len(st.softErrs) == 0 {
		return
	}
	for _, err := range st.softErrs {
		slog.Warn("缓存启动重建告警", "error", err)
	}
}

// knownVolumeNames 返回新布局可接受的卷名集合 = 配置声明的卷 ∪ 状态库记录里出现的卷。
//
// 为什么要并入状态库记录的卷：`declared==0` 的用户卷专用池在静态配置里看不到卷名，但
// 其状态库条目带着卷名；新布局物理名首段即卷名，重启重建凭此确定性归属，无需启发式。
// 配置声明的卷始终接受（容忍状态库丢失后仅凭配置恢复）。
func (p *Pool) knownVolumeNames() map[string]struct{} {
	known := make(map[string]struct{}, len(p.cfg.Volumes))
	for _, v := range p.cfg.Volumes {
		known[v] = struct{}{}
	}
	for _, e := range p.store.Snapshot() {
		if e.Volume != "" {
			known[e.Volume] = struct{}{}
		}
	}
	return known
}

// parseWholeLocalName 把完整条目物理名 `<卷名>/<Path>` 还原为条目身份（Ref 除 Owner 外
// 填好，Owner 由调用方按数据面 Key 规则填充）。
//
// 首段须是安全段名且落在 known 集合内；余段构成 Path（须至少含 "/" 即 owner 段）。任一不满足
// 返回 false（调用方按无法归属处理）。
func parseWholeLocalName(localName string, known map[string]struct{}) (EntryRef, bool) {
	vol, rest, ok := strings.Cut(localName, "/")
	if !ok || rest == "" {
		return EntryRef{}, false
	}
	if !storage.ValidSegmentName(vol) || isReservedSegment(vol) {
		return EntryRef{}, false
	}
	if _, ok := known[vol]; !ok {
		return EntryRef{}, false
	}
	if !validRebuiltPath(rest) {
		return EntryRef{}, false
	}
	return EntryRef{Volume: vol, Path: rest}, true
}

// addSet 往「键 → 卷集合」里登记一个卷。
func addSet(m map[string]map[string]struct{}, key, volume string) {
	set, ok := m[key]
	if !ok {
		set = make(map[string]struct{}, 1)
		m[key] = set
	}
	set[volume] = struct{}{}
}

// singleKey 返回单元素集合里的唯一键；空集或多元素返回 false。
func singleKey(m map[string]struct{}) (string, bool) {
	if len(m) != 1 {
		return "", false
	}
	for k := range m {
		return k, true
	}
	return "", false
}
