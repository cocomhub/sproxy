// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 记录迁移（migrateRecords/relocateLegacyRecords）（rebuild.go 拆分，2026-12，纯搬移）。
package cache

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path"
	"path/filepath"
)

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
	// 继续检查旧路径；rename 会给出真实失败原因（awaiting_upload 据此保留旧文件）。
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
	if e.State == StateAwaitingUpload {
		st.migratedAwaitingUpload++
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

// handleMigrateRecordFailure 处理单条记录迁移失败：awaiting_upload 保留旧文件并标记 LegacyPath
// （唯一副本不可丢）；clean/unverified 丢弃记录（可重建）。
func (p *Pool) handleMigrateRecordFailure(e Entry, root *cacheRoot, legacyRel string, cause error, st *rebuildStats) {
	if e.State != StateAwaitingUpload {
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
	slog.Warn("旧布局迁移失败，已保留 awaiting_upload 旧文件并标记 LegacyPath（读/补传双路径兜底）",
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

// relocateLegacyRecords 在**已是新布局**的池上重试历史迁移失败的 awaiting_upload 旧文件（幂等）。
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
		slog.Warn("awaiting_upload 旧布局文件搬正失败（保留 LegacyPath，下次重试）",
			"volume", e.Volume, "path", e.Path, "error", err)
		return false
	}
	p.clearLegacyPath(e, st)
	return true
}
