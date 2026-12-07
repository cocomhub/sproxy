// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 孤儿迁移与临时文件清理（rebuild.go 拆分，2026-12，纯搬移）。
package cache

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
)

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
		return // 迁移保留的 awaiting_upload 旧文件：不登记、不删除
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
		// 每次启动重试）。awaiting_upload 的 rename 失败走记录迁移分支（保留旧文件），不经此处。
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
// 常规扫描/迁移遍历据此跳过这些文件：它们是迁移失败而特意保留的 awaiting_upload 唯一副本，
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
		if seg != "" && isReservedSegment(seg) {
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
	// 临时文件可能出现在两处：状态库目录本身（清单/awaiting_upload/access）与**分片子目录**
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
