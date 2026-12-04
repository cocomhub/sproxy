// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// fsstat.go —— 缓存盘的**物理事实统计**（只读自检，供运维核对「盘上 vs 状态库」）。
//
// 为什么需要（2026-12-03）：删/淘汰/失效会清空父目录（prune.go），历史残留由启动重建回收
// （rebuild.go 的 empty_dirs_pruned），但**运维无法判断当前是否已收敛**——此前只能手工
// `find <盘根> -type f | wc -l`、`find -type d -empty | wc -l` 再与 `cache entries --limit 1`
// 里的 total 心算对比。
//
// 本文件只做**只读**统计（不删、不修、不登记），并且遵守两条与读路径相同的安全约束：
//   - 所有遍历经 `os.Root` 围栏（`readRootDir`），**不跟随符号链接**（目录链接不下探）；
//   - 不解析条目身份、不依赖状态库（统计的是「盘上真实有什么」）。
//
// 开销：O(盘上文件数)，与池规模线性相关。调用方（HTTP handler）应只在运维显式请求时触发，
// 不要放进周期性巡检。
package cache

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"strings"
)

// FSStat 是一块缓存盘的物理事实统计。
type FSStat struct {
	Index int `json:"index"`
	// Root 是盘根绝对路径（非 admin 调用方可能被上层脱敏）。
	Root string `json:"root"`
	// Entries 是状态库中记在该盘上的条目数（含 awaiting_upload/unverified）。
	Entries int `json:"entries"`
	// Files 是盘上**普通文件**数（不含符号链接/设备文件）。
	Files int `json:"files"`
	// Dirs 是目录数（不含盘根本身）。
	Dirs int `json:"dirs"`
	// EmptyDirs 是**空目录**数。收敛后应只剩结构锚点（`<卷名>/`、`.sproxy-*/<卷名>/`）。
	EmptyDirs int `json:"empty_dirs"`
	// AnchorEmptyDirs 是其中**结构锚点**的空目录数（卷段与命名空间段：被「卷是否存在」
	// 「保留前缀」逻辑引用，设计上永不删除）。
	//
	// 为什么单列：`EmptyDirs > 0` 时运维无法判断「是不是还有残留该清」——生产实测收敛后仍报
	// 「2 个空目录」，其实两个都是锚点（`.sproxy-staging/.sproxy-parts`、`.sproxy-staging/mydisk`），
	// 反复重启也不会消失。有了这一列，结论行才能说「只剩锚点（正常）」而不是误导人去重启。
	AnchorEmptyDirs int `json:"anchor_empty_dirs"`
	// StagingFiles 是 `.sproxy-staging/` 下残留的中间文件数（正常应接近 0：上传结束即删）。
	StagingFiles int `json:"staging_files"`
	// Bytes 是盘上普通文件**总字节**（含 staging 中间文件，与 Files 同口径），用于与池的
	// 记账字节（`GET /api/cache/pools` 的 `used`）对比 —— 两者差得远就是记账漂移。
	Bytes int64 `json:"bytes"`
	// OrphanFiles 是「盘上多出来的普通文件数」（`max(0, Files-Entries)`，**不为负**）。
	//
	// 判读（**不要当精确值**）：一个条目对应一个物理文件，但盘上还可能有未登记的历史遗留
	// （旧布局迁移失败、重建跳过的非法名）。非 0 时结合 `cache entries` 与重建日志
	// （`skipped_unparsed` / `skipped_invalid`）判断，而不是据此自动删除。
	OrphanFiles int `json:"orphan_files"`
	// MissingFiles 是「账本有条目但盘上没有对应文件」的数量（`max(0, Entries-Files)`）。
	//
	// 为什么与 OrphanFiles 分开（2026-12-04）：旧实现只有一个有符号差值，账本多于盘上时
	// `orphan_files` 为**负数**，而 CLI 只有「盘上比状态库多 N 个」一条分支 ⇒ 输出
	// 「多 -2 个普通文件」（文案与事实相反）。这个场景恰是**缓存文件被外部删除/盘部分损坏**，
	// 读会 miss 回源自愈，但运维需要看见它。
	MissingFiles int `json:"missing_files"`
	// Walk errors 是本盘遍历中跳过的子树数（权限/IO）：>0 表示统计不完整，结论需谨慎。
	WalkErrors int `json:"walk_errors"`
}

// FSStat 返回各盘物理事实统计（只读）。ctx 取消即停（返回已统计部分与 ctx 错误）。
//
// 池已关闭 ⇒ ErrPoolClosed；重建进行中 ⇒ ErrRebuilding（此时盘正在被扫描/改写，统计无意义）。
func (p *Pool) FSStat(ctx context.Context) ([]FSStat, error) {
	if p == nil {
		return nil, ErrPoolClosed
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if p.rebuilding.Load() {
		return nil, ErrRebuilding
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, ErrPoolClosed
	}
	roots := make(map[int]*cacheRoot, len(p.roots))
	maps.Copy(roots, p.roots)
	indexes := make([]int, 0, len(roots))
	for idx := range roots {
		indexes = append(indexes, idx)
	}
	p.mu.Unlock()

	// 每盘状态库条目数（一次遍历，按 Storage 分桶；不排序、不构造键）。
	perDisk := make(map[int]int, len(roots))
	p.store.Range(func(e Entry) bool {
		perDisk[e.Storage]++
		return true
	})

	out := make([]FSStat, 0, len(indexes))
	for _, idx := range indexes {
		root := roots[idx]
		if root == nil {
			continue
		}
		st := FSStat{Index: idx, Root: root.path, Entries: perDisk[idx]}
		if err := ctx.Err(); err != nil {
			return out, err
		}
		w := &fsStatWalker{root: root, st: &st}
		if err := w.walk("."); err != nil {
			// 只有盘根不可读才算硬错误；子目录问题已在内部计 walkErrors。
			return out, fmt.Errorf("cache: 统计存储盘 %d: %w", idx, err)
		}
		// staging 中间文件**不是**孤儿：它们不属于任何条目，但也未被登记（上传结束即删）。
		if diff := st.Files - st.StagingFiles - st.Entries; diff > 0 {
			st.OrphanFiles = diff
		} else {
			st.MissingFiles = -diff
		}
		out = append(out, st)
	}
	return out, nil
}

// fsStatWalker 是只读统计的遍历游标。
type fsStatWalker struct {
	root *cacheRoot
	st   *FSStat
}

// walk 统计一个目录（rel 为 root 相对名，根为 "."）；返回错误只用于盘根不可读。
func (w *fsStatWalker) walk(rel string) error {
	entries, err := readRootDir(w.root.h, rel)
	if err != nil {
		if rel == "." {
			return err
		}
		w.st.WalkErrors++
		return nil
	}
	for _, d := range entries {
		w.visit(rel, d)
	}
	return nil
}

// visit 按目录项类型计入统计（目录递归、普通文件计数、其余忽略）。
func (w *fsStatWalker) visit(rel string, d fs.DirEntry) {
	child := joinRootRel(rel, d.Name())
	switch {
	case d.IsDir():
		if d.Type()&fs.ModeSymlink != 0 {
			return // 目录链接不下探（与读路径同口径：不跟随被放入的链接）
		}
		w.countDir(child)
		_ = w.walk(child)
	case d.Type().IsRegular():
		// 盘根下的 `.sproxy-*` 普通文件是**本层/装配层的内部文件**（如 `.sproxy-cache.lock`
		// 跨进程锁），不是缓存条目 —— 计入会让 `orphan_files` 恒假阳性（生产实测：条目 107、
		// 盘上 108，差的那个就是 0 字节锁文件）。
		if rel == "." && hasReservedNamePrefix(d.Name()) {
			return
		}
		w.st.Files++
		if info, ierr := d.Info(); ierr == nil {
			w.st.Bytes += info.Size()
		}
		if isStagingNamespaceRel(filepathToSlash(child)) {
			w.st.StagingFiles++
		}
	}
	// 符号链接/设备文件/套接字：既不是条目也不计入（与「非普通文件按未命中处理」同口径）。
}

// countDir 计入一个目录（根目录本身不计），并统计其中为空者。
func (w *fsStatWalker) countDir(rel string) {
	w.st.Dirs++
	if empty, ok := w.dirEmpty(rel); ok && empty {
		w.st.EmptyDirs++
		if isAnchorDir(rel) {
			w.st.AnchorEmptyDirs++
		}
	}
}

// isAnchorDir 报告目录是否处在**保留层级**（低于等于 pruneKeepSegments 的段数）。
//
// 与 prune.go 的保留规则**同源**（复用 pruneKeepSegments/pruneMayRemove）：凡
// `pruneMayRemove` 判定「已到保留层级」的目录，就是设计上永不删除的锚点。
func isAnchorDir(rel string) bool {
	rel = filepathToSlash(rel)
	return !pruneMayRemove(rel, pruneKeepSegments(rel))
}

// hasReservedNamePrefix 报告名字是否以内部保留前缀开头（`.sproxy-`，大小写不敏感）。
func hasReservedNamePrefix(name string) bool {
	return len(name) >= len(reservedNamePrefix) &&
		strings.EqualFold(name[:len(reservedNamePrefix)], reservedNamePrefix)
}

// dirEmpty 报告该目录是否为空（只读一次 ReadDir）；不可读时 ok=false。
func (w *fsStatWalker) dirEmpty(rel string) (empty, ok bool) {
	entries, err := readRootDir(w.root.h, rel)
	if err != nil {
		return false, false
	}
	return len(entries) == 0, true
}
