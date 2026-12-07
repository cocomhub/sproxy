// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// legacy 布局探测与迁移（resolve/parse/migrate/probe）（rebuild.go 拆分，2026-12，纯搬移）。
package cache

import (
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/cocomhub/sproxy/pkg/storage"
)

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
	if !storage.ValidSegmentName(vol) || isReservedSegment(vol) {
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
// 历史迁移失败而保留的 awaiting_upload 旧文件（幂等搬正）。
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
//     - awaiting_upload 失败 ⇒ **保留旧文件**并置 `LegacyPath=true`（唯一本地副本，读/补传
//     双路径兜底），绝不可丢。
//  2. **盘上无记录的旧布局文件**：用 legacyVolumeResolver 尽力归属，可归属则 rename 到
//     新路径并登记 unverified；不可归属删除（缓存盘根是专有目录，孤儿既不可读也不可补传）。
//  3. 全部相关盘都成功处理后才写 `layout=1` 并 Flush；任一盘不可用 ⇒ 保持 0，下次启动
//     重试（迁移幂等：已在新路径的文件不会重复搬动）。
//
// 迁移在 `Rebuild` 的 rebuilding 标志下独占执行；同盘 rename 不跨文件系统（无 EXDEV）。
func (p *Pool) migrateLayout(indexes []int, known map[string]struct{}, layoutKnown bool, st *rebuildStats) error {
	// **盘缺席必须阻断「完成」判定**：本函数只审判 indexes（= 已打开盘），未挂载/打开的盘
	// 完全不在视野。若在盘缺席时写 layout=1，下次该盘恢复后旧布局 awaiting_upload 唯一副本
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
		"migrated", st.migrated, "awaiting_upload", st.migratedAwaitingUpload,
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
// 候选判据：普通文件、非保留命名空间/前缀、不在 claimed（迁移保留的 awaiting_upload）、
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
