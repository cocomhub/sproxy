// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 本文件实现缓存池的**启动重建**：把物理目录与状态库对账，使二者一致。
//
// 重建的三个不可协商的语义：
//  1. **绝不把新发现的条目置为 clean**。状态库缺失/损坏时，盘上完整文件一律登记为
//     unverified（与远端 Stat 一致后才由后台核对升 clean）；否则「本地有、远端没有」
//     的内容会被当成 clean 参与淘汰，数据随之丢失。
//  2. **只清理缓存自有的中间产物**，且只在缓存自有目录内精确匹配：各盘下保留命名空间
//     `.sproxy-staging/` 中的 `<name>.sproxy-staging.<nonce>.tmp`，以及**本池**状态库的
//     临时残留（stateTempPrefix 给出的 `.cache-state-<本池标识>-*.tmp`）。绝不对共享目录
//     做通配删除，也不会波及同目录其它池的临时文件。
//  3. **重算每盘已用字节**。状态库记录存在但物理文件缺失（外部删除/盘被抹）会让种子
//     记账高估；重建按「盘上真实存在且仍是条目」的文件重新汇总（并计入在途预留），
//     回填选盘器。
package cache

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// rebuildBatchSize 是启动重建每处理多少个目录项后让出一次调度（或按 RebuildPause 停顿）。
	// 大池启动时全量扫描会长时间独占磁盘与 CPU；分批让出使启动不至于长时间卡顿。
	rebuildBatchSize = 256
)

// partSuffixRe 匹配部分条目的窗口位点后缀（形如 `.W<window>.<off>-<end>`，锚定行尾）。
//
// 与 EntryRef.LocalName 的构造严格互逆（往返关系由 rebuild_test.go 的
// TestRebuild_PartLocalNameRoundTrip 锁定）：LocalName 是全仓唯一构造点，本正则只做解析。
var partSuffixRe = regexp.MustCompile(`\.W([0-9]+)\.([0-9]+)-([0-9]+)$`)

// rebuildStats 是一次启动重建的计数（仅用于日志/诊断，不改动池语义）。
type rebuildStats struct {
	disks             int
	skippedDisks      int
	walkErrors        int
	stagingRemoved    int
	stateTempsRemoved int
	retained          int
	added             int
	replaced          int
	removed           int
	lostLocalOnly     int
	skippedUnparsed   int
	skippedInvalid    int
	// skippedNoVolume 是「物理文件本身合法但无法归属到任何已声明卷」的条数
	// （装配未配置 Volumes，或多卷共池时无法唯一推断）。与物理名非法分开计数：
	// 前者是装配/配置问题，后者是数据问题。这些文件**会被删除**（缓存盘根是专有目录，
	// 无法归属的普通文件既不可读也不可补传，留着只会永久占盘）。
	skippedNoVolume int
	// noVolumeRemoved 是其中实际被删除的文件数（删除失败/末段非普通文件不进这里）。
	noVolumeRemoved int
	duplicates      int
	softErrs        []error
}

// diskEntry 是盘上确认为**普通文件**的一条条目物理事实。
type diskEntry struct {
	// ref 是从物理名反解出的条目身份（Volume 由 volumeResolver 归属）。
	ref EntryRef
	// storage 是文件所在的盘索引（物理位置为准，不信任状态库旧值）。
	storage int
	size    int64
	mtime   int64
}

// Rebuild 扫描各盘并重建状态库与记账。
//
// **调用时机是硬约束**：只允许在池对外暴露写入之前调用一次（启动重建）。重建期间
// `rebuilding` 置位，BeginWrite/Commit/InvalidatePrefix 一律返回 ErrRebuilding。
//
// **一次性**：运行期重复调用会删除在途 staging 中间文件（它们属于正在进行的写事务），
// 因此重建完成后再次调用返回 `ErrAlreadyBuilt`（调用方据此判定装配错误）。需要重新对账
// 请重建进程（启动重建是唯一正当入口）。
//
// 行为：
//   - 各盘下 `.sproxy-staging/` 内的 write-transaction 中间文件与**本池**状态库的
//     临时残留（stateTempPrefix 精确前缀）被删除；
//   - 盘上普通文件若已由状态库记录且盘索引/大小/mtime 一致 ⇒ 保留原记录（clean 仍是
//     clean，不降级）；任一不符 ⇒ 以物理为准改写为 unverified；
//   - 盘上存在但状态库无记录 ⇒ 新建 unverified 条目（Rebuilt=true），**绝不置 clean**；
//   - 状态库记录存在而盘上已无对应普通文件 ⇒ 移除记录（clean/unverified 为自愈；
//     local_only 的数据已不在，补传无从谈起，移除并单列告警计数）；
//   - 部分条目从 `.sproxy-parts/<Path>.W<Window>.<Off>-<End>` 还原 Part；
//   - 物理名无法解析/不安全 ⇒ 跳过并计入 skippedInvalid；无法归属到已声明卷 ⇒ 计入
//     skippedNoVolume（装配问题，单列计数并在未声明 Volumes 时告警）；
//   - 最后按状态库（已与盘对齐）重算每盘 Used（含在途预留），并回填选盘器（available
//     沿用最近探测值，未知传 -1）。
//
// 盘级问题（根目录启动时不可打开 ⇒ 该盘已在 Open 被排除出池；打开后根目录被移走/句柄不可
// 用 ⇒ 本轮整体跳过）不视为致命：该盘整体跳过（**不**因此清除它上面的记录），缓存是加速层，
// 启动不因个别盘异常而失败。只有状态库持久化失败等硬错误才返回，调用方据此告警即可。
func (p *Pool) Rebuild() error {
	p.rebuildMu.Lock()
	defer p.rebuildMu.Unlock()

	p.mu.Lock()
	closed := p.closed
	built := p.built
	indexes := make([]int, 0, len(p.roots))
	for idx := range p.roots {
		indexes = append(indexes, idx)
	}
	p.mu.Unlock()
	if closed {
		return ErrPoolClosed
	}
	if built {
		return ErrAlreadyBuilt
	}
	sort.Ints(indexes)

	p.rebuilding.Store(true)
	p.rebuildEpoch.Add(1)
	defer p.rebuilding.Store(false)
	if p.rebuildHook != nil {
		p.rebuildHook()
	}

	st := &rebuildStats{disks: len(indexes)}
	if len(p.cfg.Volumes) == 0 {
		slog.Warn("缓存池未声明 Volumes：重建不会登记新发现的文件，且会删除盘上无法归属的孤儿文件",
			"state_path", p.store.path, "disks", indexes)
	}
	seen := make(map[string]diskEntry)
	resolver := p.newVolumeResolver()
	scanned := make(map[int]bool, len(indexes))
	for _, idx := range indexes {
		if !p.scanDisk(idx, seen, resolver, st) {
			st.skippedDisks++
			continue
		}
		scanned[idx] = true
	}

	if n, err := cleanStateTemps(p.store.path); err != nil {
		st.softErrs = append(st.softErrs, err)
	} else {
		st.stateTempsRemoved = n
	}

	if err := p.reconcileRebuild(seen, scanned, st); err != nil {
		return err
	}

	p.recountUsage()
	p.markBuilt()
	p.logRebuild(st)
	return nil
}

// markBuilt 记录「启动重建已完成」（后续 Rebuild 调用返回 ErrAlreadyBuilt）。
func (p *Pool) markBuilt() {
	p.mu.Lock()
	p.built = true
	p.mu.Unlock()
}

// scanDisk 遍历一张盘，返回 false 表示该盘被整体跳过（根目录不可用）。
//
// 遍历自己实现（不经 fs.FS 视图）：读目录、下探都经盘根句柄的 Open/ReadDir 完成，
// 所有路径相对句柄，根目录在启动后被替换成符号链接也不会让扫描读到根外（也不会把根外内容
// 登记成条目）。除根自身外**逐级 Lstat**祖先段，末段非普通文件或末段是符号链接一律不登记
// ——不跟随任何被放入的链接，也不把它们当中间文件删除。
func (p *Pool) scanDisk(idx int, seen map[string]diskEntry, resolver volumeResolver, st *rebuildStats) bool {
	root, ok := p.roots[idx]
	if !ok {
		st.softErrs = append(st.softErrs, fmt.Errorf("cache: 重建跳过存储盘 %d（根目录未打开）", idx))
		return false
	}
	w := &rebuildWalker{pool: p, root: root, idx: idx, seen: seen, resolver: resolver, st: st}
	if err := w.walkDir("."); err != nil {
		st.softErrs = append(st.softErrs, fmt.Errorf("cache: 重建遍历存储盘 %d 失败: %w", idx, err))
		return false
	}
	return true
}

// rebuildWalker 是一次盘遍历的游标（逐目录读取，不构造第二份目录视图）。
type rebuildWalker struct {
	pool     *Pool
	root     *cacheRoot
	idx      int
	seen     map[string]diskEntry
	resolver volumeResolver
	st       *rebuildStats
	// processed 是已处理的非目录项计数（分批让出调度用）。
	processed int
}

// walkDir 读取并处理一个目录（rel 为 root 相对名，根为 "."）。
//
// 只有根目录读取失败才返回错误（整盘跳过）；单个子目录不可读只计 walkErrors 并跳过该子树
// （缓存是加速层，不因个别目录异常整体失败）。
func (w *rebuildWalker) walkDir(rel string) error {
	entries, err := readRootDir(w.root.h, rel)
	if err != nil {
		if rel == "." {
			return err
		}
		w.st.walkErrors++
		w.st.softErrs = append(w.st.softErrs, fmt.Errorf("cache: 重建遍历 %q: %w", w.root.abs(rel), err))
		return nil
	}
	for _, d := range entries {
		child := joinRootRel(rel, d.Name())
		if d.IsDir() && !w.isLink(d) {
			_ = w.walkDir(child) // 子目录错误已在内部计数（见上），不会向外传播
			continue
		}
		w.processed++
		if w.processed%rebuildBatchSize == 0 {
			w.pool.pauseRebuild()
		}
		w.pool.classifyRebuildFile(w.idx, filepath.ToSlash(child), w.resolver, w.seen, w.st)
	}
	return nil
}

// isLink 报告目录项是否为符号链接（目录链接不下探：不跟随被放入的链接）。
func (w *rebuildWalker) isLink(d fs.DirEntry) bool {
	return d.Type()&fs.ModeSymlink != 0
}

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
func (p *Pool) classifyRebuildFile(idx int, rel string, resolver volumeResolver, seen map[string]diskEntry, st *rebuildStats) {
	segs := strings.Split(rel, "/")
	if isStagingNamespaceRel(rel) {
		p.removeStagingLeftover(idx, rel, st)
		return
	}
	var ref EntryRef
	if len(segs) > 1 && strings.EqualFold(segs[0], partsNamespace) {
		var ok bool
		ref, ok = parsePartLocalName(rel)
		if !ok {
			st.skippedUnparsed++
			return
		}
	} else {
		ref = EntryRef{Path: rel}
	}
	if !validRebuiltPath(ref.Path) {
		st.skippedInvalid++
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
	volume, ok := resolver.resolve(ref.Path, ref.Owner)
	if !ok {
		// 物理文件本身合法，只是无法归属到已声明卷（装配未配置 Volumes，或多卷共池时
		// 无法唯一推断）。缓存盘根是**配置校验过的专有目录**（只为缓存服务），无法归属的
		// 普通文件既不会被登记、也不会被补传/淘汰引用 ⇒ 留着只会永久占盘（孤儿）。
		// 因此显式计数并删除；这是唯一让「盘上残留」收敛的通道（否则每次启动都只剩告警）。
		st.skippedNoVolume++
		p.removeUnattributable(idx, rel, st)
		return
	}
	ref.Volume = volume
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
	if rerr := root.h.Remove(filepath.FromSlash(rel)); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
		st.softErrs = append(st.softErrs, fmt.Errorf("cache: 重建删除中间文件 %q: %w", root.abs(rel), rerr))
		return
	}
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
	if st.lostLocalOnly > 0 {
		slog.Warn("缓存重建发现 local_only 的本地数据已不存在，记录已移除（补传无从谈起）",
			"count", st.lostLocalOnly, "state_path", p.store.path)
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
			if p.retainUnjudgeableLocked(e, scanned) {
				st.retained++
				continue
			}
			p.store.Delete(e.Ref())
			st.removed++
			if e.State == StateLocalOnly {
				st.lostLocalOnly++
			}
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
		"retained", st.retained, "added", st.added, "replaced", st.replaced, "removed", st.removed,
		"lost_local_only", st.lostLocalOnly, "skipped_unparsed", st.skippedUnparsed,
		"skipped_invalid", st.skippedInvalid, "skipped_no_volume", st.skippedNoVolume,
		"no_volume_removed", st.noVolumeRemoved,
		"duplicates", st.duplicates,
		"walk_errors", st.walkErrors, "soft_errors", len(st.softErrs),
		"state_path", p.store.path)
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

// volumeResolver 把盘上的相对路径归属到池所服务的某个卷，对整盘扫描期间**只取一次**
// 状态库快照（扫描可能很长，逐文件取快照是 O(n²)）。
//
// 物理名不含卷名，因此：单卷池直接归属；多卷池只接受**唯一**可推断的归属（同路径的既有
// 记录，或同 owner 的既有记录只剩一个卷），否则不归属（跳过登记，绝不猜）。推断只看
// **Config.Volumes 已声明的卷**——池配置变更后遗留的旧卷记录可能仍在状态库/盘上，绝不能
// 把内容归属到已下线、本池不再服务的卷。池未配置任何卷（装配遗漏）时同样不归属——宁可
// 少登记，也不把 A 卷的内容记成 B 卷的缓存。
type volumeResolver struct {
	volumes []string
	// declared 是已声明卷集合（多卷归属推断的过滤条件；单卷/零卷时不构建）。
	declared map[string]struct{}
	byPath   map[string]map[string]struct{}
	byOwner  map[string]map[string]struct{}
}

// newVolumeResolver 构造扫描期的归属解析器（在 mu 外取一次快照）。
func (p *Pool) newVolumeResolver() volumeResolver {
	r := volumeResolver{volumes: p.cfg.Volumes}
	if len(r.volumes) <= 1 {
		return r
	}
	r.declared = make(map[string]struct{}, len(r.volumes))
	for _, v := range r.volumes {
		r.declared[v] = struct{}{}
	}
	r.byPath = make(map[string]map[string]struct{})
	r.byOwner = make(map[string]map[string]struct{})
	for _, e := range p.store.Snapshot() {
		if !r.isDeclared(e.Volume) {
			continue
		}
		addSet(r.byPath, e.Path, e.Volume)
		addSet(r.byOwner, e.Owner, e.Volume)
	}
	return r
}

// isDeclared 报告 volume 是否属于本池声明的卷集合。
func (r volumeResolver) isDeclared(volume string) bool {
	_, ok := r.declared[volume]
	return ok
}

// resolve 返回路径应归属的卷。
func (r volumeResolver) resolve(path, owner string) (string, bool) {
	if len(r.volumes) == 1 {
		return r.volumes[0], true
	}
	if len(r.volumes) == 0 {
		return "", false
	}
	if v, ok := singleKey(r.byPath[path]); ok {
		return v, true
	}
	if len(r.byPath[path]) == 0 {
		if v, ok := singleKey(r.byOwner[owner]); ok {
			return v, true
		}
	}
	return "", false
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

// parsePartLocalName 把部分条目的物理名还原成条目身份（Owner/Path/Part 填好，Volume 留空）。
//
// 物理名形状由 EntryRef.LocalName 唯一决定：
// `.sproxy-parts/<Path>.W<Window>.<Off>-<End>`（End 为开区间）。命名空间段按大小写不敏感
// 识别（Windows/macOS 上 `.SPROXY-PARTS` 会别名到同一目录），但我们自己从不写出大小写变体。
func parsePartLocalName(localName string) (EntryRef, bool) {
	if len(localName) <= len(partsNamespace) || localName[len(partsNamespace)] != '/' {
		return EntryRef{}, false
	}
	if !strings.EqualFold(localName[:len(partsNamespace)], partsNamespace) {
		return EntryRef{}, false
	}
	rest := localName[len(partsNamespace)+1:]
	m := partSuffixRe.FindStringSubmatch(rest)
	if m == nil {
		return EntryRef{}, false
	}
	window, err := strconv.Atoi(m[1])
	if err != nil {
		return EntryRef{}, false
	}
	off, err := strconv.ParseInt(m[2], 10, 64)
	if err != nil {
		return EntryRef{}, false
	}
	end, err := strconv.ParseInt(m[3], 10, 64)
	if err != nil {
		return EntryRef{}, false
	}
	path := rest[:len(rest)-len(m[0])]
	if path == "" {
		return EntryRef{}, false
	}
	return EntryRef{Path: path, Part: &Part{Window: window, Off: off, End: end}}, true
}

// validRebuiltPath 是重建期的额外路径约束：至少 `owner/...` 两段（身份必须以 owner 为首段，
// 单段路径不是合法键空间）。逐段安全校验由调用方随后的 EntryRef.Validate 完成。
func validRebuiltPath(path string) bool {
	if path == "" {
		return false
	}
	return strings.Contains(path, "/")
}

// ownerOf 返回路径首段（owner 归属的唯一来源，见设计 §6.1：不从路径解析 AK）。
func ownerOf(path string) string {
	if before, _, ok := strings.Cut(path, "/"); ok {
		return before
	}
	return path
}

// slashRel 已移除：重建遍历改用盘根句柄逐目录读取，无需再做「绝对路径 → 相对路径」
// 的字符串裁剪（那正是根目录被替换后可能落到根外路径解析的入口）。

// cleanStateTemps 删除**本池**状态库的临时文件残留（stateTempPrefix(path) 精确前缀 +
// stateTempSuffix 后缀），返回删除数。
//
// 同一目录可能存放多个池的快照（`<storage_root>/meta/cache/<pool>.json`），前缀里嵌入了
// 本池标识，且该标识**不含 `-`**（见 safeStateTempTag），因此任意两个池的前缀都不会互相
// 包含——另一个池正在写入的临时文件不会被误删（删掉会让它的 rename 以 ENOENT 失败、
// 丢失一次快照落盘）。只扫描状态库目录与 `<base>.d/` 分片子目录，且只删本池前缀的
// `.tmp`——不删其它池的临时文件，也不删其它用途的文件。
func cleanStateTemps(statePath string) (int, error) {
	prefix := stateTempPrefix(statePath)
	// 临时文件可能出现在两处：状态库目录本身（清单/local_only/access）与**分片子目录**
	// `<base>.d/`（分片按盘写在该目录内）。只按本池前缀匹配，绝不删别的目录/别的池的
	// 临时文件（本池前缀不含 `-`，任意两池前缀不会互相包含）。
	dirs := []string{filepath.Dir(statePath), filepath.Join(filepath.Dir(statePath), filepath.Base(stateBasePath(statePath))+shardDirSuffix)}
	var removed int
	var errs []error
	for _, dir := range dirs {
		n, derr := removeTempsInDir(dir, prefix)
		removed += n
		if derr != nil {
			errs = append(errs, derr)
		}
	}
	return removed, errors.Join(errs...)
}

// removeTempsInDir 删除 dir 内由本池前缀产生的临时文件（目录不存在视为无残留）。
func removeTempsInDir(dir, prefix string) (int, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil
		}
		return 0, fmt.Errorf("cache: 重建读取状态库目录 %q: %w", dir, err)
	}
	removed := 0
	var errs []error
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, stateTempSuffix) {
			continue
		}
		full := filepath.Join(dir, name)
		if rerr := os.Remove(full); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
			errs = append(errs, fmt.Errorf("cache: 重建删除状态库临时文件 %q: %w", full, rerr))
			continue
		}
		removed++
	}
	return removed, errors.Join(errs...)
}
