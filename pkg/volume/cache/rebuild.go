// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 本文件实现缓存池的**启动重建**：把物理目录与状态库对账，使二者一致。
//
// 重建的三个不可协商的语义：
//  1. **绝不把新发现的条目置为 clean**。状态库缺失/损坏时，盘上完整文件一律登记为
//     unverified（与远端 Stat 一致后才由后台核对升 clean）；否则「本地有、远端没有」
//     的内容会被当成 clean 参与淘汰，数据随之丢失。
//  2. **只清理缓存自有的中间产物**，且只在缓存自有目录内精确匹配：各盘下保留命名空间
//     `.sproxy-staging/` 中的 `<name>.sproxy-staging.<nonce>.tmp`，以及状态库同目录下
//     由 writeSnapshotAtomic 生成的 `.cache-state-*.tmp`。绝不对共享目录做通配删除。
//  3. **重算每盘已用字节**。状态库记录存在但物理文件缺失（外部删除/盘被抹）会让种子
//     记账高估；重建按「盘上真实存在且仍是条目」的文件重新汇总，并回填选盘器。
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
	// stateTempPrefix / stateTempSuffix 是状态库原子替换所生成临时文件的精确形状
	// （见 writeSnapshotAtomic 的 os.CreateTemp(dir, ".cache-state-*.tmp")）。
	stateTempPrefix = ".cache-state-"
	stateTempSuffix = ".tmp"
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
	duplicates        int
	softErrs          []error
}

// diskEntry 是盘上确认为**普通文件**的一条条目物理事实。
type diskEntry struct {
	// ref 是从物理名反解出的条目身份（Volume 由 resolveVolume 归属）。
	ref EntryRef
	// storage 是文件所在的盘索引（物理位置为准，不信任状态库旧值）。
	storage int
	size    int64
	mtime   int64
}

// Rebuild 扫描各盘并重建状态库与记账，是池投入使用前的对账入口（可重复调用，幂等）。
//
// 行为：
//   - 各盘下 `.sproxy-staging/` 内的中间文件与状态库同目录的 `.cache-state-*.tmp` 被删除；
//   - 盘上普通文件若已由状态库记录且大小一致 ⇒ 保留原记录（clean 仍是 clean，不降级）；
//     记录与物理不一致（大小不符/换了盘）⇒ 以物理为准改写为 unverified；
//   - 盘上存在但状态库无记录 ⇒ 新建 unverified 条目（Rebuilt=true），**绝不置 clean**；
//   - 状态库记录存在而盘上已无对应普通文件 ⇒ 移除记录（clean/unverified 为自愈；
//     local_only 的数据已不在，补传无从谈起，移除并单列告警计数）；
//   - 部分条目从 `.sproxy-parts/<Path>.W<Window>.<Off>-<End>` 还原 Part；
//   - 无法解析/不安全/无法归属卷的物理名一律跳过并计数（不猜测、不登记）；
//   - 最后按状态库（已与盘对齐）重算每盘 Used，并回填选盘器（available 沿用最近探测值，
//     未知传 -1）。
//
// 盘级问题（根目录缺失/不是目录/是符号链接/单目录不可读）不视为致命：该盘整体跳过
// （**不**因此清除它上面的记录），缓存是加速层，启动不因个别盘异常而失败。只有状态库
// 持久化失败等硬错误才返回，调用方据此告警即可。
func (p *Pool) Rebuild() error {
	p.rebuildMu.Lock()
	defer p.rebuildMu.Unlock()

	p.mu.Lock()
	closed := p.closed
	indexes := make([]int, 0, len(p.roots))
	for idx := range p.roots {
		indexes = append(indexes, idx)
	}
	p.mu.Unlock()
	if closed {
		return ErrPoolClosed
	}
	sort.Ints(indexes)

	st := &rebuildStats{disks: len(indexes)}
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
	p.logRebuild(st)
	return nil
}

// scanDisk 遍历一张盘，返回 false 表示该盘被整体跳过（根目录不可用）。
//
// 遍历不跟随符号链接（filepath.WalkDir 的语义），因此盘内被放入的符号链接既不会被
// 当成条目，也不会被当作中间文件删除。
func (p *Pool) scanDisk(idx int, seen map[string]diskEntry, resolver volumeResolver, st *rebuildStats) bool {
	root := p.roots[idx]
	info, err := os.Lstat(root)
	if err != nil {
		st.softErrs = append(st.softErrs, fmt.Errorf("cache: 重建跳过存储盘 %d（%q 不可访问）: %w", idx, root, err))
		return false
	}
	if !info.IsDir() {
		st.softErrs = append(st.softErrs, fmt.Errorf("cache: 重建跳过存储盘 %d（%q 不是目录）", idx, root))
		return false
	}

	processed := 0
	walkErr := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			st.walkErrors++
			st.softErrs = append(st.softErrs, fmt.Errorf("cache: 重建遍历 %q: %w", path, walkErr))
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		processed++
		if processed%rebuildBatchSize == 0 {
			p.pauseRebuild()
		}
		rel, ok := slashRel(root, path)
		if !ok {
			st.skippedInvalid++
			return nil
		}
		p.classifyRebuildFile(idx, rel, d, resolver, seen, st)
		return nil
	})
	if walkErr != nil {
		st.softErrs = append(st.softErrs, fmt.Errorf("cache: 重建遍历存储盘 %d 失败: %w", idx, walkErr))
		return false
	}
	return true
}

// pauseRebuild 在批间让出调度；配置了 RebuildPause 时停顿该时长（启动限速）。
func (p *Pool) pauseRebuild() {
	if p.cfg.RebuildPause > 0 {
		time.Sleep(p.cfg.RebuildPause)
		return
	}
	runtime.Gosched()
}

// classifyRebuildFile 把单个物理文件分流为：中间文件（删除）、部分条目、完整条目、
// 或跳过并计数。
func (p *Pool) classifyRebuildFile(idx int, rel string, d fs.DirEntry, resolver volumeResolver, seen map[string]diskEntry, st *rebuildStats) {
	segs := strings.Split(rel, "/")
	if len(segs) > 1 && strings.EqualFold(segs[0], stagingNamespace) {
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
	info, err := d.Info()
	if err != nil || !info.Mode().IsRegular() {
		st.skippedInvalid++
		return
	}
	ref.Owner = ownerOf(ref.Path)
	volume, ok := resolver.resolve(ref.Path, ref.Owner)
	if !ok {
		st.skippedInvalid++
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

// removeStagingLeftover 删除缓存自有的 write-transaction 中间文件。
//
// 只删除名字命中 `<name>.sproxy-staging.<nonce>.tmp` 的**普通文件**：保留命名空间
// `.sproxy-staging/` 是缓存独占的（远端路径不可能落进来），但仍要求形状匹配，避免把
// 未来该命名空间下的其它产物（或外部误放的文件）一并删掉。
func (p *Pool) removeStagingLeftover(idx int, rel string, st *rebuildStats) {
	_, base := splitLocalName(rel)
	if !strings.Contains(base, stagingInfix) || !strings.HasSuffix(base, stagingSuffix) {
		st.skippedUnparsed++
		return
	}
	full := filepath.Join(p.roots[idx], filepath.FromSlash(rel))
	info, err := os.Lstat(full)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			st.softErrs = append(st.softErrs, fmt.Errorf("cache: 重建检查中间文件 %q: %w", full, err))
		}
		return
	}
	if !info.Mode().IsRegular() {
		// 符号链接/目录等一律不删（它们不是本层创建的中间文件）。
		return
	}
	if rerr := os.Remove(full); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
		st.softErrs = append(st.softErrs, fmt.Errorf("cache: 重建删除中间文件 %q: %w", full, rerr))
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
		key := e.ref().key()
		found, ok := seen[key]
		if !ok {
			if p.retainUnjudgeableLocked(e, scanned) {
				st.retained++
				continue
			}
			p.store.Delete(e.ref())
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
// 判据是**盘上物理事实**（盘索引、大小、mtime 纳秒）：任一不符都说明文件被外部改动或
// 换过盘，原 clean 已不可信 ⇒ 调用方改写为 unverified。记录缺 mtime（旧快照/外部写入 0）
// 时只按大小与盘判定——那已足以排除「文件被替换成另一个完整文件」的常见情形吗？不能，
// 但缺 mtime 的记录没有任何更强证据可用，只能保守地接受；有 mtime 时一律参与比对。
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

// recountUsage 用与盘对齐后的状态库重算每盘已用字节，并回填选盘器。
//
// 这是任务 6 记账种子的修正口：种子按「状态库记录」累加，记录存在而文件缺失时会高估；
// 重建已把幽灵记录移除、把新文件登记入账，因此此处按最终记录汇总即为物理真值。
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
		"skipped_invalid", st.skippedInvalid, "duplicates", st.duplicates,
		"walk_errors", st.walkErrors, "soft_errors", len(st.softErrs),
		"state_path", p.store.path)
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
// 记录，或同 owner 的既有记录只剩一个卷），否则不归属（跳过登记，绝不猜）。池未配置任何
// 卷（装配遗漏）时同样不归属——宁可少登记，也不把 A 卷的内容记成 B 卷的缓存。
type volumeResolver struct {
	volumes []string
	byPath  map[string]map[string]struct{}
	byOwner map[string]map[string]struct{}
}

// newVolumeResolver 构造扫描期的归属解析器（在 mu 外取一次快照）。
func (p *Pool) newVolumeResolver() volumeResolver {
	r := volumeResolver{
		volumes: p.cfg.Volumes,
		byPath:  make(map[string]map[string]struct{}),
		byOwner: make(map[string]map[string]struct{}),
	}
	if len(r.volumes) <= 1 {
		return r
	}
	for _, e := range p.store.Snapshot() {
		addSet(r.byPath, e.Path, e.Volume)
		addSet(r.byOwner, e.Owner, e.Volume)
	}
	return r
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
	if i := strings.Index(path, "/"); i >= 0 {
		return path[:i]
	}
	return path
}

// slashRel 返回 path 相对 root 的 "/" 分隔路径；path 不在 root 下时返回 false。
func slashRel(root, path string) (string, bool) {
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

// cleanStateTemps 删除状态库所在目录下由 writeSnapshotAtomic 生成的临时文件
// （精确前缀 `.cache-state-` + 后缀 `.tmp`）。
//
// 只在本快照自己的目录内按**精确形状**匹配，绝不扫别的目录、也不删别的 `.tmp`
// （该目录可能同时存放同池的其它元数据）。
func cleanStateTemps(statePath string) (int, error) {
	dir := filepath.Dir(statePath)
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
		if !strings.HasPrefix(name, stateTempPrefix) || !strings.HasSuffix(name, stateTempSuffix) {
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
