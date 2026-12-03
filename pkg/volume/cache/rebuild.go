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
	"fmt"
	"io/fs"
	"log/slog"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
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
	disks              int
	skippedDisks       int
	walkErrors         int
	stagingRemoved     int
	stateTempsRemoved  int
	retained           int
	added              int
	replaced           int
	removed            int
	lostAwaitingUpload int
	skippedUnparsed    int
	skippedInvalid     int
	// skippedNoVolume 是「物理文件本身合法但无法归属到任何已声明卷」的条数
	// （装配未配置 Volumes，或旧布局文件在多卷池中无法唯一推断）。与物理名非法分开计数：
	// 前者是装配/配置问题，后者是数据问题。这些文件**会被删除**（缓存盘根是专有目录，
	// 无法归属的普通文件既不可读也不可补传，留着只会永久占盘）。
	// 新布局（卷名为首段）的完整条目无需启发式归属；本计数主要覆盖**旧布局**迁移时的孤儿。
	skippedNoVolume int
	// emptyDirsPruned 是重建期回收的**空目录**数（历史残留：删除路径只清自己经过的链路，
	// 更早遗留的空壳只能靠全盘扫描收敛）。
	emptyDirsPruned int
	// noVolumeRemoved 是其中实际被删除的文件数（删除失败/末段非普通文件不进这里）。
	noVolumeRemoved int
	// migrated / migratedAwaitingUpload / migrateKept 是旧布局一次性迁移的计数（见 migrateLayout）。
	//   - migrated：成功 rename 到新布局的条目数；
	//   - migratedAwaitingUpload：其中 awaiting_upload 的条数；
	//   - migrateKept：awaiting_upload 迁移失败而保留旧文件（标记 LegacyPath）的条数；
	//   - migrateDropped：clean/unverified 迁移失败而丢弃记录（可重建）的条数。
	migrated               int
	migratedAwaitingUpload int
	migrateKept            int
	migrateDropped         int
	duplicates             int
	softErrs               []error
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
//     awaiting_upload 的数据已不在，补传无从谈起，移除并单列告警计数）；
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
	// claimed 是「仍按旧布局路径保留的 awaiting_upload 条目物理名」：遍历时跳过，不登记也不删。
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
			// 子目录处理完后**尝试回收空目录**：删除路径（prune.go）只会清自己经过的链路，
			// 而历史残留（本能力上线前产生的壳）不会再被任何删除动作访问到 ⇒ 只能靠一次全盘
			// 扫描收敛。此处 `rebuilding=true`（池拒绝写入）⇒「为空」的判定是确定的；
			// 运行期不能这么做（并发写入可能刚建了目录，RemoveAll 会误删条目）。
			w.pruneIfEmpty(child)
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

// pruneIfEmpty 在重建期回收一个**空的**子目录（只删空目录：`Remove` 对非空返回 ENOTEMPTY）。
//
// 保留层级与运行期 pruneEmptyParents 一致：`<卷名>/` 与 `.sproxy-*/<卷名>/` 是结构锚点
// （被「卷是否存在」「保留前缀」逻辑引用），不删。
func (w *rebuildWalker) pruneIfEmpty(child string) {
	rel := filepath.ToSlash(child)
	if rel == "." || rel == "" {
		return
	}
	// staging 命名空间内只回收**容器路径链**的空目录（历史中间文件被删后留下的壳，生产实测
	// 曾累积 33 个）；末段命中「中间文件形态」（`*.sproxy-staging.<nonce>.tmp`）的目录**保留**
	// —— 那不是本层创建的，重建对 staging 的既有语义是「只清形状匹配的普通文件，其余原样」。
	if strings.HasPrefix(rel, stagingNamespace+"/") {
		if strings.Contains(path.Base(rel), stagingInfix) {
			return
		}
	} else if rel == stagingNamespace {
		return
	}
	keep := pruneKeepSegments(rel)
	if !pruneMayRemove(rel, keep) {
		return // 已到保留层级：不动
	}
	if !w.root.removeDirIfEmpty(rel) {
		return // 非空（有真实条目/子目录仍占用）或错误：保留
	}
	w.st.emptyDirsPruned++
}

// isLink 报告目录项是否为符号链接（目录链接不下探：不跟随被放入的链接）。
func (w *rebuildWalker) isLink(d fs.DirEntry) bool {
	return d.Type()&fs.ModeSymlink != 0
}
