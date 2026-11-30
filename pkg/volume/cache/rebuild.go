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
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/pkg/storage"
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
	// （装配未配置 Volumes，或旧布局文件在多卷池中无法唯一推断）。与物理名非法分开计数：
	// 前者是装配/配置问题，后者是数据问题。这些文件**会被删除**（缓存盘根是专有目录，
	// 无法归属的普通文件既不可读也不可补传，留着只会永久占盘）。
	// 新布局（卷名为首段）的完整条目无需启发式归属；本计数主要覆盖**旧布局**迁移时的孤儿。
	skippedNoVolume int
	// noVolumeRemoved 是其中实际被删除的文件数（删除失败/末段非普通文件不进这里）。
	noVolumeRemoved int
	// migrated / migratedLocalOnly / migrateKept 是旧布局一次性迁移的计数（见 migrateLayout）。
	//   - migrated：成功 rename 到新布局的条目数；
	//   - migratedLocalOnly：其中 local_only 的条数；
	//   - migrateKept：local_only 迁移失败而保留旧文件（标记 LegacyPath）的条数；
	//   - migrateDropped：clean/unverified 迁移失败而丢弃记录（可重建）的条数。
	migrated          int
	migratedLocalOnly int
	migrateKept       int
	migrateDropped    int
	duplicates        int
	softErrs          []error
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
		slog.Warn("缓存池未声明 Volumes：新布局条目仍按物理名首段归属卷；旧布局文件无法归属者会被删除",
			"state_path", p.store.path, "disks", indexes)
	}
	// 物理布局 v1（卷名为首段）的归属集合 = 配置声明的卷 ∪ 状态库记录里出现的卷
	// （后者覆盖 `declared==0` 的用户卷专用池）。旧布局迁移只对**声明卷**做启发式归属
	// （见 migrateLayout），与既有安全口径一致。
	known := p.knownVolumeNames()
	// 旧布局一次性迁移（仅 Layout==0）：把状态库记录与盘上旧布局文件搬到新路径。
	// 迁移在 rebuilding 标志下独占（本方法已置位），同盘 rename 无 EXDEV。
	if err := p.migrateIfLegacy(indexes, known, st); err != nil {
		return err
	}
	seen := make(map[string]diskEntry)
	claimed := p.claimedLegacyNames()
	scanned := make(map[int]bool, len(indexes))
	for _, idx := range indexes {
		if !p.scanDisk(idx, seen, known, claimed, p.preserveUnknownLayout(), st) {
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
func (p *Pool) scanDisk(idx int, seen map[string]diskEntry, known map[string]struct{}, claimed map[string]struct{}, preserveUnknown bool, st *rebuildStats) bool {
	root, ok := p.roots[idx]
	if !ok {
		st.softErrs = append(st.softErrs, fmt.Errorf("cache: 重建跳过存储盘 %d（根目录未打开）", idx))
		return false
	}
	w := &rebuildWalker{pool: p, root: root, idx: idx, seen: seen, known: known, claimed: claimed, preserveUnknown: preserveUnknown, st: st}
	if err := w.walkDir("."); err != nil {
		st.softErrs = append(st.softErrs, fmt.Errorf("cache: 重建遍历存储盘 %d 失败: %w", idx, err))
		return false
	}
	return true
}

// rebuildWalker 是一次盘遍历的游标（逐目录读取，不构造第二份目录视图）。
type rebuildWalker struct {
	pool *Pool
	root *cacheRoot
	idx  int
	seen map[string]diskEntry
	// known 是新布局可接受的卷名集合（配置声明 ∪ 状态库记录中的卷）。
	known map[string]struct{}
	// claimed 是「仍按旧布局路径保留的 local_only 条目物理名」：遍历时跳过，不登记也不删。
	claimed map[string]struct{}
	// preserveUnknown 为 true 时，无法归属的文件只计数、**不删除**（布局不可判定的安全侧）。
	preserveUnknown bool
	st              *rebuildStats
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
		w.pool.classifyRebuildFile(w.idx, filepath.ToSlash(child), w.known, w.claimed, w.preserveUnknown, w.seen, w.st)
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
//
// **布局 v1（卷名为首段）**：完整条目首段 = 卷名（须在 known 集合内且为安全段名），余段
// = Path；部分条目 `<partsNamespace>/<卷名>/<Path>.W...`。旧布局（无卷名段）的文件在本轮
// 迁移后**不应再出现**；若仍出现（迁移保留的 local_only 旧文件已由 claimed 跳过，其它则
// 属于无法归属的孤儿）按既有口径删除。
func (p *Pool) classifyRebuildFile(idx int, rel string, known, claimed map[string]struct{}, preserveUnknown bool, seen map[string]diskEntry, st *rebuildStats) {
	segs := strings.Split(rel, "/")
	if isStagingNamespaceRel(rel) {
		p.removeStagingLeftover(idx, rel, st)
		return
	}
	if _, isClaimed := claimed[rel]; isClaimed {
		// 迁移时 rename 失败而特意保留的 local_only 旧文件：不登记、不删除。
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
	if e.State == StateLocalOnly {
		st.lostLocalOnly++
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
		"retained", st.retained, "added", st.added, "replaced", st.replaced, "removed", st.removed,
		"lost_local_only", st.lostLocalOnly, "skipped_unparsed", st.skippedUnparsed,
		"skipped_invalid", st.skippedInvalid, "skipped_no_volume", st.skippedNoVolume,
		"no_volume_removed", st.noVolumeRemoved,
		"migrated", st.migrated, "migrated_local_only", st.migratedLocalOnly,
		"migrate_kept", st.migrateKept, "migrate_dropped", st.migrateDropped,
		"duplicates", st.duplicates,
		"walk_errors", st.walkErrors, "soft_errors", len(st.softErrs),
		"state_path", p.store.path)
	if st.migrateKept > 0 {
		slog.Warn("旧布局迁移有 local_only 条目 rename 失败，已保留旧文件并标记 LegacyPath（读/补传双路径兜底）",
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
	if !storage.ValidSegmentName(vol) || hasReservedPrefix(vol) {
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

// legacyVolumeResolver 把**旧布局**（物理名不含卷名段）的相对路径归属到池所服务的某个卷。
//
// 仅用于旧布局一次性迁移；新布局（卷名为首段）无需启发式归属。语义与既有口径一致：
// 单卷池直接归属；多卷池只接受**唯一**可推断的归属（同路径的既有记录，或同 owner 的既有
// 记录只剩一个卷），否则不归属（跳过登记，绝不猜）。推断只看 **Config.Volumes 已声明的卷**。
type legacyVolumeResolver struct {
	volumes []string
	// declared 是已声明卷集合（多卷归属推断的过滤条件；单卷/零卷时不构建）。
	declared map[string]struct{}
	byPath   map[string]map[string]struct{}
	byOwner  map[string]map[string]struct{}
}

// newLegacyVolumeResolver 构造旧布局迁移期的归属解析器（在 mu 外取一次快照）。
func (p *Pool) newLegacyVolumeResolver() legacyVolumeResolver {
	r := legacyVolumeResolver{volumes: p.cfg.Volumes}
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
		if _, ok := r.declared[e.Volume]; !ok {
			continue
		}
		addSet(r.byPath, e.Path, e.Volume)
		addSet(r.byOwner, e.Owner, e.Volume)
	}
	return r
}

// resolve 返回路径应归属的卷（仅声明集合内）。
func (r legacyVolumeResolver) resolve(path, owner string) (string, bool) {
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

// parsePartLocalName 把部分条目的物理名还原成条目身份（布局 v1：卷名段在 parts 命名空间内）。
//
// 物理名形状由 EntryRef.LocalName 唯一决定：
// `.sproxy-parts/<卷名>/<Path>.W<Window>.<Off>-<End>`（End 为开区间）。卷名段须在 known 集合
// 内且为安全段名。命名空间段按大小写不敏感识别（Windows/macOS 上 `.SPROXY-PARTS` 会别名到
// 同一目录），但我们自己从不写出大小写变体。
func parsePartLocalName(localName string, known map[string]struct{}) (EntryRef, bool) {
	if len(localName) <= len(partsNamespace) || localName[len(partsNamespace)] != '/' {
		return EntryRef{}, false
	}
	if !strings.EqualFold(localName[:len(partsNamespace)], partsNamespace) {
		return EntryRef{}, false
	}
	rest := localName[len(partsNamespace)+1:]
	vol, rest, ok := strings.Cut(rest, "/")
	if !ok || rest == "" {
		return EntryRef{}, false
	}
	if !storage.ValidSegmentName(vol) || hasReservedPrefix(vol) {
		return EntryRef{}, false
	}
	if _, ok := known[vol]; !ok {
		return EntryRef{}, false
	}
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
	return EntryRef{Volume: vol, Path: path, Part: &Part{Window: window, Off: off, End: end}}, true
}

// layoutV1 是当前缓存物理布局版本（卷名为首段），持久化在状态库清单 `layout` 字段。
const layoutV1 = 1

// migrateIfLegacy 是 Rebuild 的布局迁移入口：`layout==0` 执行一次性迁移，已是 v1 则重试
// 历史迁移失败而保留的 local_only 旧文件（幂等搬正）。
func (p *Pool) migrateIfLegacy(indexes []int, known map[string]struct{}, st *rebuildStats) error {
	layout, layoutKnown := p.store.Layout()
	if layout != 0 {
		p.relocateLegacyRecords(st)
		return nil
	}
	return p.migrateLayout(indexes, known, layoutKnown, st)
}

// preserveUnknownLayout 报告常规扫描是否应保留「无法归属」的文件（不删）。
//
// 仅在状态库缺失/损坏（布局不可判定）时为 true：那可能是新布局的用户卷文件或旧布局待迁移
// 文件，误删风险大于收益。
func (p *Pool) preserveUnknownLayout() bool {
	layout, layoutKnown := p.store.Layout()
	return layout == 0 && !layoutKnown
}

// parseLegacyPartLocalName 解析**旧布局**的部分条目物理名（无卷名段）：
// `.sproxy-parts/<Path>.W<Window>.<Off>-<End>`。仅供一次性迁移使用。
func parseLegacyPartLocalName(localName string) (EntryRef, bool) {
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

// migrateLayout 执行旧布局（无卷名段）→ 布局 v1（卷名为首段）的**一次性迁移**。
//
// 步骤（顺序不可交换）：
//  1. **状态库记录**：逐条算新旧物理名；新路径不存在且旧路径文件存在 ⇒ 同盘 rename。
//     - clean/unverified 失败 ⇒ 丢弃记录（缓存内容可重建，绝不阻断迁移）；
//     - local_only 失败 ⇒ **保留旧文件**并置 `LegacyPath=true`（唯一本地副本，读/补传
//     双路径兜底），绝不可丢。
//  2. **盘上无记录的旧布局文件**：用 legacyVolumeResolver 尽力归属，可归属则 rename 到
//     新路径并登记 unverified；不可归属删除（缓存盘根是专有目录，孤儿既不可读也不可补传）。
//  3. 全部相关盘都成功处理后才写 `layout=1` 并 Flush；任一盘不可用 ⇒ 保持 0，下次启动
//     重试（迁移幂等：已在新路径的文件不会重复搬动）。
//
// 迁移在 `Rebuild` 的 rebuilding 标志下独占执行；同盘 rename 不跨文件系统（无 EXDEV）。
func (p *Pool) migrateLayout(indexes []int, known map[string]struct{}, layoutKnown bool, st *rebuildStats) error {
	// **盘缺席必须阻断「完成」判定**：本函数只审判 indexes（= 已打开盘），未挂载/打开的盘
	// 完全不在视野。若在盘缺席时写 layout=1，下次该盘恢复后旧布局 local_only 唯一副本
	// 既无 LegacyPath 标记又无法归属（扫描口径只看物理名）⇒ 被当孤儿删除（数据丢失）。
	allDisksOpen := len(indexes) == distinctStorageIndexes(p.cfg.Storages)
	complete := p.migrateRecords(st)
	if !layoutKnown {
		return p.adoptLayoutAfterProbe(indexes, known, complete, allDisksOpen)
	}
	resolver := p.newLegacyVolumeResolver()
	for _, idx := range indexes {
		root, ok := p.roots[idx]
		if !ok {
			complete = false
			continue
		}
		if !p.migrateDiskOrphans(idx, root, resolver, known, st) {
			complete = false
		}
	}
	if !allDisksOpen {
		complete = false
	}
	if !complete {
		slog.Warn("旧布局迁移未完全完成（存在不可用盘），保持 layout=0 下次启动重试",
			"state_path", p.store.path)
		return nil
	}
	p.store.SetLayout(layoutV1)
	if err := p.store.Flush(); err != nil {
		return fmt.Errorf("cache: 旧布局迁移后落盘状态库: %w", err)
	}
	slog.Info("缓存旧布局迁移完成（物理路径已含卷名段）",
		"migrated", st.migrated, "local_only", st.migratedLocalOnly,
		"kept_legacy", st.migrateKept, "dropped", st.migrateDropped,
		"state_path", p.store.path)
	return nil
}

// adoptLayoutAfterProbe 处理「清单缺失/损坏（布局不可判定）」：探测盘上是否还有旧布局候选，
// 仅在**全部相关盘已打开且迁移/探测均完成且无候选**时认定 v1；否则保持 layout=0。
//
// 无候选 ⇒ 认定布局 v1（全新池/状态库丢失但内容已是新布局）；有候选 ⇒ 保持 layout=0，
// **不按启发式搬动/删除**（安全侧：宁可留旧文件，也不误删）。
func (p *Pool) adoptLayoutAfterProbe(indexes []int, known map[string]struct{}, migrateComplete, allDisksOpen bool) error {
	hasLegacy, probeComplete := p.probeLegacyLayout(indexes, known, p.claimedLegacyNames())
	if !migrateComplete || !probeComplete || !allDisksOpen {
		slog.Warn("旧布局探测因存储盘不可用/迁移未完成而未完成，保持 layout=0 下次启动重试",
			"state_path", p.store.path, "all_disks_open", allDisksOpen,
			"migrate_complete", migrateComplete, "probe_complete", probeComplete)
		return nil
	}
	if hasLegacy {
		slog.Warn("状态库缺失/损坏但盘上存在旧布局候选文件：保持 layout=0（仅迁移可证明的记录，" +
			"不按启发式删除盘上文件）")
		return nil
	}
	p.store.SetLayout(layoutV1)
	if err := p.store.Flush(); err != nil {
		return fmt.Errorf("cache: 布局探测后落盘状态库: %w", err)
	}
	return nil
}

// distinctStorageIndexes 返回配置里不同盘索引的数量。
//
// 用去重计数而非 len(cfg.Storages)：同一 Index 重复出现时 openStorages 只认首次，直接比
// 长度会把「全部盘均已打开」误判成「有盘缺席」（让迁移永久停在 layout=0）。
func distinctStorageIndexes(storages []Storage) int {
	seen := make(map[int]struct{}, len(storages))
	for _, s := range storages {
		seen[s.Index] = struct{}{}
	}
	return len(seen)
}

// probeLegacyLayout 探测盘上是否仍存在**旧布局候选**文件（无状态库时判定物理布局）。
//
// 候选判据：普通文件、非保留命名空间/前缀、不在 claimed（迁移保留的 local_only）、
// 且首段（部分条目为命名空间后的首段）不是已知卷名。返回 (hasLegacy, allScanned)。
func (p *Pool) probeLegacyLayout(indexes []int, known, claimed map[string]struct{}) (bool, bool) {
	w := &legacyProbeWalker{pool: p, known: known, claimed: claimed, complete: true}
	for _, idx := range indexes {
		root, ok := p.roots[idx]
		if !ok {
			w.complete = false
			continue
		}
		w.root = root
		if err := w.walk("."); err != nil {
			w.complete = false
		}
		if w.found {
			// 已确证存在旧布局候选：无需继续探测其余盘。
			break
		}
	}
	return w.found, w.complete
}

// legacyProbeWalker 遍历一块盘寻找旧布局候选（只读，不改动任何文件）。
type legacyProbeWalker struct {
	pool     *Pool
	root     *cacheRoot
	known    map[string]struct{}
	claimed  map[string]struct{}
	found    bool
	complete bool
}

func (w *legacyProbeWalker) walk(rel string) error {
	entries, err := readRootDir(w.root.h, rel)
	if err != nil {
		if rel == "." {
			return err
		}
		// 子目录不可读 ⇒ 该子树未探测，结论不可判定（complete=false，调用方不写 layout=1）。
		w.complete = false
		return nil
	}
	for _, d := range entries {
		child := joinRootRel(rel, d.Name())
		if d.IsDir() && d.Type()&fs.ModeSymlink == 0 {
			if err := w.walk(child); err != nil {
				w.complete = false
			}
			continue
		}
		if w.found {
			continue
		}
		w.classify(filepath.ToSlash(child))
	}
	return nil
}

func (w *legacyProbeWalker) classify(rel string) {
	if isStagingNamespaceRel(rel) {
		return
	}
	if _, ok := w.claimed[rel]; ok {
		return
	}
	segs := strings.Split(rel, "/")
	if len(segs) > 1 && strings.EqualFold(segs[0], partsNamespace) {
		w.classifyPart(rel, segs)
		return
	}
	if hasAnyReservedSegment(segs) {
		return
	}
	if _, ok := parseWholeLocalName(rel, w.known); ok {
		return // 新布局
	}
	w.markIfRegularCandidate(rel)
}

// classifyPart 判定 `.sproxy-parts/` 子树里的文件是否旧布局部分条目候选。
func (w *legacyProbeWalker) classifyPart(rel string, segs []string) {
	if _, ok := parsePartLocalName(rel, w.known); ok {
		return // 新布局
	}
	if hasAnyReservedSegment(segs[1:]) {
		return
	}
	ref, ok := parseLegacyPartLocalName(rel)
	if ok && validRebuiltPath(ref.Path) {
		w.markIfRegularCandidate(rel)
	}
}

// markIfRegularCandidate 在 rel 是普通文件时标记「存在旧布局候选」。
//
// 已知边界：`Lstat` 失败（瞬时 IO/权限）只静默跳过——既不置 `found` 也不置
// `complete=false`。这是探测侧的保守限制：单个文件探测失败不会让整次探测被判「不可判定」，
// 但可能漏报该候选。此刻**代价方向安全**：probe 只用于「无候选才认定 v1」；漏报一个候选
// 最多让状态库损坏的池被误认 v1，而该判定本身还要求 `migrateComplete && allDisksOpen`。
// 若后续把 probe 用于更激进的自动动作，需先改为「失败即 complete=false」。
func (w *legacyProbeWalker) markIfRegularCandidate(rel string) {
	if !validRebuiltPath(rel) {
		return
	}
	if info, err := w.root.h.Lstat(filepath.FromSlash(rel)); err == nil && info.Mode().IsRegular() {
		w.found = true
	}
}

// migrateRecords 把状态库记录的物理文件从旧布局搬到新布局（步骤 1）。返回相关盘是否全部可用。
func (p *Pool) migrateRecords(st *rebuildStats) bool {
	complete := true
	for _, e := range p.store.Snapshot() {
		root, ok := p.roots[e.Storage]
		if !ok {
			complete = false
			continue
		}
		if !p.migrateOneRecord(e, root, st) {
			complete = false
		}
	}
	return complete
}

// migrateOneRecord 迁移单条记录的物理文件；返回 false 表示该记录检查出现不可判定错误
// （盘级异常，迁移不算完整）。
func (p *Pool) migrateOneRecord(e Entry, root *cacheRoot, st *rebuildStats) bool {
	ref := e.Ref()
	newRel := ref.LocalName()
	legacyRel := ref.legacyLocalName()
	if _, nerr := root.h.Lstat(filepath.FromSlash(newRel)); nerr == nil {
		p.clearLegacyPath(e, st)
		return true
	}
	// 新路径探测失败（含父目录被占位成普通文件的 ENOTDIR）⇒ 按「尚不存在」处理，
	// 继续检查旧路径；rename 会给出真实失败原因（local_only 据此保留旧文件）。
	info, lerr := root.h.Lstat(filepath.FromSlash(legacyRel))
	if lerr != nil {
		if errors.Is(lerr, fs.ErrNotExist) {
			return true // 两处都不存在：幽灵记录，交由 reconcile 处理
		}
		st.softErrs = append(st.softErrs, fmt.Errorf("cache: 迁移检查旧路径 %q: %w", root.abs(legacyRel), lerr))
		return false
	}
	if !info.Mode().IsRegular() {
		return true // 非普通文件：交由 reconcile 清理记录
	}
	if rerr := renameEntryFile(root, legacyRel, newRel); rerr != nil {
		p.handleMigrateRecordFailure(e, root, legacyRel, rerr, st)
		return true
	}
	st.migrated++
	if e.State == StateLocalOnly {
		st.migratedLocalOnly++
	}
	p.clearLegacyPath(e, st)
	return true
}

// clearLegacyPath 清除记录的 LegacyPath 标记（如需）并落状态库。
func (p *Pool) clearLegacyPath(e Entry, st *rebuildStats) {
	if !e.LegacyPath {
		return
	}
	e.LegacyPath = false
	if perr := p.store.Put(e); perr != nil {
		st.softErrs = append(st.softErrs, perr)
	}
}

// handleMigrateRecordFailure 处理单条记录迁移失败：local_only 保留旧文件并标记 LegacyPath
// （唯一副本不可丢）；clean/unverified 丢弃记录（可重建）。
func (p *Pool) handleMigrateRecordFailure(e Entry, root *cacheRoot, legacyRel string, cause error, st *rebuildStats) {
	if e.State != StateLocalOnly {
		p.store.Delete(e.Ref())
		st.migrateDropped++
		slog.Warn("旧布局迁移失败，丢弃可重建的缓存记录（clean/unverified）",
			"volume", e.Volume, "path", e.Path, "state", e.State, "error", cause)
		return
	}
	st.migrateKept++
	if !e.LegacyPath {
		e.LegacyPath = true
		if perr := p.store.Put(e); perr != nil {
			st.softErrs = append(st.softErrs, perr)
		}
	}
	slog.Warn("旧布局迁移失败，已保留 local_only 旧文件并标记 LegacyPath（读/补传双路径兜底）",
		"volume", e.Volume, "path", e.Path, "path_on_disk", root.abs(legacyRel), "error", cause)
}

// renameEntryFile 把盘根内的旧布局文件移到新布局路径（建父目录后 rename）。
func renameEntryFile(root *cacheRoot, legacyRel, newRel string) error {
	if err := root.h.MkdirAll(path.Dir(newRel), 0o700); err != nil {
		return fmt.Errorf("cache: 迁移创建目标目录: %w", err)
	}
	if err := root.h.Rename(filepath.FromSlash(legacyRel), filepath.FromSlash(newRel)); err != nil {
		return fmt.Errorf("cache: 迁移 rename %q → %q: %w", root.abs(legacyRel), root.abs(newRel), err)
	}
	return nil
}

// relocateLegacyRecords 在**已是新布局**的池上重试历史迁移失败的 local_only 旧文件（幂等）。
//
// 迁移失败只置 `LegacyPath=true` 保留旧文件；本函数每次启动尝试搬正，成功后清标记，
// 使「临时磁盘错误/权限修复」后无需人工干预即可收敛到新布局。
func (p *Pool) relocateLegacyRecords(st *rebuildStats) {
	for _, e := range p.store.Snapshot() {
		if !e.LegacyPath {
			continue
		}
		root, ok := p.roots[e.Storage]
		if !ok {
			continue
		}
		if p.relocateOne(e, root, st) {
			st.migrated++
		}
	}
}

// relocateOne 尝试把一条 LegacyPath 记录搬正；返回是否真的搬动（已在新路径/旧文件不在/
// 搬动失败都返回 false，失败时保留标记等下次重试）。
func (p *Pool) relocateOne(e Entry, root *cacheRoot, st *rebuildStats) bool {
	ref := e.Ref()
	newRel := ref.LocalName()
	if _, err := root.h.Lstat(filepath.FromSlash(newRel)); err == nil {
		p.clearLegacyPath(e, st)
		return false
	}
	legacyRel := ref.legacyLocalName()
	if info, err := root.h.Lstat(filepath.FromSlash(legacyRel)); err != nil || !info.Mode().IsRegular() {
		return false
	}
	if err := renameEntryFile(root, legacyRel, newRel); err != nil {
		slog.Warn("local_only 旧布局文件搬正失败（保留 LegacyPath，下次重试）",
			"volume", e.Volume, "path", e.Path, "error", err)
		return false
	}
	p.clearLegacyPath(e, st)
	return true
}

// migrateOrphanWalker 遍历一块盘，迁移「状态库无记录」的旧布局文件（步骤 2）。
type migrateOrphanWalker struct {
	pool     *Pool
	root     *cacheRoot
	idx      int
	resolver legacyVolumeResolver
	known    map[string]struct{}
	claimed  map[string]struct{}
	st       *rebuildStats
	// complete 为 false 表示遍历中出现不可判定错误（该盘迁移不算完成）。
	complete bool
}

// migrateDiskOrphans 迁移一块盘上的旧布局孤儿文件；返回该盘是否处理完整。
func (p *Pool) migrateDiskOrphans(idx int, root *cacheRoot, resolver legacyVolumeResolver, known map[string]struct{}, st *rebuildStats) bool {
	w := &migrateOrphanWalker{
		pool: p, root: root, idx: idx, resolver: resolver, known: known,
		claimed: p.claimedLegacyNames(), st: st, complete: true,
	}
	if err := w.walk("."); err != nil {
		st.softErrs = append(st.softErrs, fmt.Errorf("cache: 旧布局迁移遍历存储盘 %d 失败: %w", idx, err))
		return false
	}
	return w.complete
}

// walk 读取并处理一个目录（rel 为 root 相对名，根为 "."）。
func (w *migrateOrphanWalker) walk(rel string) error {
	entries, err := readRootDir(w.root.h, rel)
	if err != nil {
		if rel == "." {
			return err
		}
		// 子目录不可读 ⇒ 该子树未迁移，迁移**不算完成**（否则写 layout=1 后下次启动会把
		// 该子树里的旧布局文件按孤儿删除）。
		w.st.walkErrors++
		w.st.softErrs = append(w.st.softErrs, fmt.Errorf("cache: 旧布局迁移遍历 %q: %w", w.root.abs(rel), err))
		w.complete = false
		return nil
	}
	for _, d := range entries {
		child := joinRootRel(rel, d.Name())
		if d.IsDir() && d.Type()&fs.ModeSymlink == 0 {
			if err := w.walk(child); err != nil {
				w.complete = false
			}
			continue
		}
		w.process(filepath.ToSlash(child))
	}
	return nil
}

// process 处理单个非目录项：跳过新布局/保留命名空间/已声明保留的旧文件，迁移或删除旧布局孤儿。
func (w *migrateOrphanWalker) process(rel string) {
	if isStagingNamespaceRel(rel) {
		return // 中间文件由常规重建按形态清理
	}
	if _, ok := w.claimed[rel]; ok {
		return // 迁移保留的 local_only 旧文件：不登记、不删除
	}
	segs := strings.Split(rel, "/")
	if len(segs) > 1 && strings.EqualFold(segs[0], partsNamespace) {
		w.processPart(rel, segs)
		return
	}
	if hasAnyReservedSegment(segs) {
		return // 保留前缀段不可安全落盘：保持原样（与常规扫描的 skippedInvalid 同口径）
	}
	if _, ok := parseWholeLocalName(rel, w.known); ok {
		return // 已是新布局，交给常规扫描
	}
	// 旧布局完整条目：路径本身即远端路径。
	if !validRebuiltPath(rel) || !w.pool.ancestorsRegular(w.idx, segs) {
		return
	}
	info, err := w.root.h.Lstat(filepath.FromSlash(rel))
	if err != nil || !info.Mode().IsRegular() {
		return
	}
	owner := ownerOf(rel)
	volume, ok := w.resolver.resolve(rel, owner)
	if !ok {
		w.st.skippedNoVolume++
		w.pool.removeUnattributable(w.idx, rel, w.st)
		return
	}
	w.migrateOrphan(EntryRef{Owner: owner, Volume: volume, Path: rel}, rel, info)
}

// processPart 处理 `.sproxy-parts/` 子树中的旧布局部分条目。
func (w *migrateOrphanWalker) processPart(rel string, segs []string) {
	if _, ok := parsePartLocalName(rel, w.known); ok {
		return // 新布局（含卷名段），交给常规扫描
	}
	if hasAnyReservedSegment(segs[1:]) {
		return // 路径内含保留前缀段：不可安全落盘，保持原样
	}
	ref, ok := parseLegacyPartLocalName(rel)
	if !ok || !validRebuiltPath(ref.Path) || !w.pool.ancestorsRegular(w.idx, segs) {
		return
	}
	info, err := w.root.h.Lstat(filepath.FromSlash(rel))
	if err != nil || !info.Mode().IsRegular() {
		return
	}
	ref.Owner = ownerOf(ref.Path)
	volume, ok := w.resolver.resolve(ref.Path, ref.Owner)
	if !ok {
		w.st.skippedNoVolume++
		w.pool.removeUnattributable(w.idx, rel, w.st)
		return
	}
	ref.Volume = volume
	w.migrateOrphan(ref, rel, info)
}

// migrateOrphan 把一条旧布局孤儿文件迁到新路径并登记 unverified。
func (w *migrateOrphanWalker) migrateOrphan(ref EntryRef, sourceRel string, info fs.FileInfo) {
	newRel := ref.LocalName()
	if _, err := w.root.h.Lstat(filepath.FromSlash(newRel)); err == nil {
		// 新路径已存在（重复迁移/并发写入）：不覆盖，旧文件留给常规扫描按孤儿清理。
		return
	}
	if err := renameEntryFile(w.root, sourceRel, newRel); err != nil {
		// 无记录的旧布局孤儿迁移失败：删除源文件（缓存内容可重建，不能让它永久占盘并
		// 每次启动重试）。local_only 的 rename 失败走记录迁移分支（保留旧文件），不经此处。
		slog.Warn("旧布局孤儿迁移失败，按可重建缓存删除", "path", w.root.abs(sourceRel), "error", err)
		w.pool.removeUnattributable(w.idx, sourceRel, w.st)
		return
	}
	w.st.migrated++
	now := time.Now().Unix()
	entry := Entry{
		Owner: ref.Owner, Volume: ref.Volume, Path: ref.Path,
		Size: info.Size(), MTime: info.ModTime().UnixNano(),
		State: StateUnverified, Storage: w.idx, AccessAt: now, Rebuilt: true,
	}
	if ref.Part != nil {
		part := *ref.Part
		entry.Part = &part
	}
	if perr := w.pool.store.Put(entry); perr != nil {
		w.st.softErrs = append(w.st.softErrs, perr)
	}
}

// claimedLegacyNames 返回状态库中 `LegacyPath=true` 条目的旧布局物理名集合。
//
// 常规扫描/迁移遍历据此跳过这些文件：它们是迁移失败而特意保留的 local_only 唯一副本，
// 既不登记（记录已存在）也不删除。
func (p *Pool) claimedLegacyNames() map[string]struct{} {
	out := make(map[string]struct{})
	for _, e := range p.store.Snapshot() {
		if e.LegacyPath {
			out[e.Ref().legacyLocalName()] = struct{}{}
		}
	}
	return out
}

// hasAnyReservedSegment 报告路径中任一非空段是否命中缓存保留前缀（大小写不敏感）。
func hasAnyReservedSegment(segs []string) bool {
	for _, seg := range segs {
		if seg != "" && hasReservedPrefix(seg) {
			return true
		}
	}
	return false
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
