// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// dup_cleanup.go —— **空落选容器的安全清理**（2026-11-07 用户要求）。
//
// 背景：重复容器组的「落选容器」经实测**全部只有目录 meta + 空子容器、无任何文件 meta**
// ⇒ 是「目录创建中断后重试」留下的**空容器树**，不含用户数据。清理它们可让卷的物理结构
// 与逻辑结构彻底一致。
//
// **安全约束（逐条强制）**：
//  1. 只处理重复容器组的 `others`（**权威容器绝不动**）；
//  2. 清理前逐容器校验**整棵子树无文件 meta**（`KindFileMeta`）—— 只要有一个文件就
//     **跳过并告警**（绝不为"清理"丢数据）；
//  3. 清理前把每个容器的**目录 meta 解密 JSON** 落盘留证（可追溯"删了什么"）；
//  4. **自底向上**删除（叶子先），避免非空目录删除失败；
//  5. 支持 `dryRun`（只报告不删）。

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// CleanupEmptyDuplicateContainers 清理**空**落选容器。
//
// evidenceDir 非空时把目录 meta 解密 JSON 写该目录留证（同 dup-export 的隔离结构）。
// 返回 (已清理容器数, 因含文件而跳过数, error)。
func (s *SecretdataFS) CleanupEmptyDuplicateContainers(ctx context.Context, evidenceDir string, dryRun bool) (removed, skipped, failed int, err error) {
	groups := s.dupGroupsSnapshot()
	for _, g := range groups {
		for _, o := range g.others {
			// **单个容器失败不得中止整轮**（2026-12-04 真机实测）：外部网盘删除偶发失败
			// （`baidupcs delete: 二进制失败`、限流）会让整轮在第 121/363 个容器处中止 ⇒
			// 一次性清理永远跑不完。改为逐条记录 + 继续，整轮结束后由调用方汇总；
			// 重复执行是幂等的（已删的容器不会再出现在 dupGroups）。
			out := s.cleanupEmptyGroupItem(ctx, g.rel, o, evidenceDir, dryRun)
			switch out {
			case cleanOutRemoved:
				removed++
			case cleanOutSkipped:
				skipped++
			case cleanOutFailed:
				failed++
			case cleanOutCanceled:
				return removed, skipped, failed, ctx.Err() // 上下文取消才真正中止
			}
		}
	}
	// **删除物理容器后必须失效索引快照**（批次 16 P1-3）：`snapshotRootMatches` 只比对卷根
	// **顶层**目录集合，深层容器被删时顶层不变 ⇒ 陈旧快照仍可命中并指向已删容器（读报 not found）。
	if removed > 0 && !dryRun {
		s.invalidateIndexSnapshot()
	}
	return removed, skipped, failed, nil
}

// CleanupNonConflictedDuplicateContainers 删除**无争议**重复组的落选容器（一次性收敛）。
//
// 与 `CleanupEmptyDuplicateContainers` 的区别：后者只删**空**容器；本方法删**无争议**组的全部
// 落选容器——即 `AuditDuplicateContainers` 判定 `Conflicted=false`（落选容器的每个逻辑文件都能在
// 权威容器里找到，因此删掉不丢用户可见数据）。**争议组一律跳过**（落选容器有权威容器没有的内容
// ⇒ 必须人工核对，禁止自动删除）。
//
// 安全约束（逐条有测试）：
//   - 争议组（Conflicted=true）**不删**，计入 skippedConflict 并逐条告警；
//   - 权威容器**不碰**（只处理 others）；
//   - `evidenceDir` 非空时**先导出/留证**（落选容器的解码文件 + 目录 meta JSON），再删除；
//   - `dryRun` 只打印计划，不删；
//   - 真删后失效索引快照（否则陈旧快照指向已删容器 ⇒ 读 not found）。
func (s *SecretdataFS) CleanupNonConflictedDuplicateContainers(ctx context.Context, evidenceDir string, dryRun bool) (removed, skippedConflict int, err error) {
	conflicts, aerr := s.AuditDuplicateContainers(ctx)
	if aerr != nil {
		return 0, 0, aerr
	}
	for _, c := range conflicts {
		if c.Conflicted {
			skippedConflict++
			slog.Warn("secretdata: 重复容器组存在**争议内容**，跳过清理（需人工核对后再处置）",
				"rel", c.Rel, "canonical", c.Canonical, "others", c.Others, "details", c.Details)
			continue
		}
		for _, o := range c.Others {
			if derr := s.cleanupOneNonConflictedContainer(ctx, c.Rel, o, evidenceDir, dryRun); derr != nil {
				return removed, skippedConflict, derr
			}
			removed++
		}
	}
	if removed > 0 && !dryRun {
		s.invalidateIndexSnapshot()
	}
	return removed, skippedConflict, nil
}

// cleanupOneNonConflictedContainer 处理单个**无争议**的落选容器：留证 → 删除。
func (s *SecretdataFS) cleanupOneNonConflictedContainer(ctx context.Context, groupRel, o, evidenceDir string, dryRun bool) error {
	if dryRun {
		slog.Info("[dry-run] 将清理无争议落选容器", "rel", groupRel, "container", o)
		return nil
	}
	if evidenceDir != "" {
		if _, _, eerr := s.ExportDuplicateContainer(ctx, groupRel, o, evidenceDir); eerr != nil {
			return fmt.Errorf("secretdata: 导出落选容器 %s 失败（不删除，避免无证据的丢弃）: %w", o, eerr)
		}
		if werr := s.writeCleanupEvidence(ctx, groupRel, o, evidenceDir); werr != nil {
			return fmt.Errorf("secretdata: 写清理留证失败（不删除）: %w", werr)
		}
	}
	if derr := s.deleteContainerTree(ctx, o); derr != nil {
		return derr
	}
	slog.Warn("secretdata: 已清理无争议落选容器（内容均被权威容器覆盖；已留证）",
		"rel", groupRel, "container", o)
	return nil
}

// cleanOutcome 是单条清理的结论（用于把「逐条容错」与计数解耦，控复杂度）。
type cleanOutcome int

const (
	cleanOutRemoved  cleanOutcome = iota // 已删除
	cleanOutSkipped                      // 跳过（有文件 / dry-run 不删）
	cleanOutFailed                       // 本轮失败（已记录，可重跑）
	cleanOutCanceled                     // ctx 取消（整轮中止）
)

// cleanupEmptyGroupItem 处理**一个**落选容器并归一化结论（容错：失败只记录不中止）。
func (s *SecretdataFS) cleanupEmptyGroupItem(ctx context.Context, groupRel, o, evidenceDir string, dryRun bool) cleanOutcome {
	did, cerr := s.cleanupOneEmptyContainer(ctx, groupRel, o, evidenceDir, dryRun)
	if cerr != nil {
		if ctx.Err() != nil {
			return cleanOutCanceled
		}
		slog.Warn("secretdata: 该落选容器本轮删除失败（已跳过，可重跑续跑）",
			"rel", groupRel, "container", o, "error", cerr)
		return cleanOutFailed
	}
	if did {
		return cleanOutRemoved
	}
	return cleanOutSkipped
}

// cleanupOneEmptyContainer 清理单个落选容器（**空**才删，否则跳过）。返回 (是否清理, error)。
func (s *SecretdataFS) cleanupOneEmptyContainer(ctx context.Context, groupRel, o, evidenceDir string, dryRun bool) (bool, error) {
	ok, reason, cerr := s.containerTreeIsEmpty(ctx, o)
	if cerr != nil {
		return false, cerr
	}
	if !ok {
		slog.Warn("secretdata: 落选容器含**文件**，跳过清理（保留数据，需人工处理）",
			"rel", groupRel, "container", o, "reason", reason)
		return false, nil
	}
	if !dryRun && evidenceDir != "" {
		if eerr := s.writeCleanupEvidence(ctx, groupRel, o, evidenceDir); eerr != nil {
			return false, eerr
		}
	}
	if dryRun {
		slog.Info("[dry-run] 将清理空落选容器", "rel", groupRel, "container", o)
		return true, nil
	}
	if derr := s.deleteContainerTree(ctx, o); derr != nil {
		return false, derr
	}
	slog.Warn("secretdata: 已清理空落选容器（无文件数据；目录 meta 已留证）",
		"rel", groupRel, "container", o)
	return true, nil
}

// containerTreeIsEmpty 校验整棵容器树内**无文件 meta**。返回 (是否为空, 原因, error)。
func (s *SecretdataFS) containerTreeIsEmpty(ctx context.Context, root string) (bool, string, error) {
	nodes, err := s.collectContainerTree(ctx, root)
	if err != nil {
		return false, "", err
	}
	for _, n := range nodes {
		ents, lerr := s.listInner(ctx, n.container)
		if lerr != nil {
			return false, "", lerr
		}
		for _, e := range ents {
			if !e.IsDir && shardseal.ClassifyName(e.Name) == shardseal.KindFileMeta {
				return false, fmt.Sprintf("容器 %s 含文件 meta %s", n.container, e.Name), nil
			}
		}
	}
	return true, "", nil
}

// deleteContainerTree 自底向上删除整棵容器树（叶子先 ⇒ 根目录删时空目录状态）。
func (s *SecretdataFS) deleteContainerTree(ctx context.Context, root string) error {
	if s.deleteFaultForTest != nil {
		if ferr := s.deleteFaultForTest(root); ferr != nil {
			return ferr
		}
	}
	nodes, err := s.collectContainerTree(ctx, root)
	if err != nil {
		return err
	}
	for _, node := range slices.Backward(nodes) {
		// **先清空容器内条目**（目录 meta / 空子容器），再删目录本身——否则目录非空删不掉
		// （实测：`The directory is not empty`）。
		ents, lerr := s.listInner(ctx, node.container)
		if lerr != nil {
			return fmt.Errorf("secretdata: 列举待删空容器 %q 失败: %w", node.container, lerr)
		}
		if derr := s.deleteTreeContainerEntries(ctx, node.container, ents); derr != nil {
			return derr
		}
		if derr := s.inner.Delete(ctx, node.container); derr != nil {
			return fmt.Errorf("secretdata: 删除空容器 %q 失败: %w", node.container, derr)
		}
	}
	return nil
}

// deleteTreeContainerEntries 按「数据分块 → 文件 meta → 目录 meta → 子目录」删除容器内条目。
// 数据删除失败即中止，保留后续 meta（用户 2026-12-08 裁定：数据文件先、meta 最后）。
func (s *SecretdataFS) deleteTreeContainerEntries(ctx context.Context, container string, ents []syncpkg.Entry) error {
	for _, kind := range []shardseal.NameKind{shardseal.KindChunk, shardseal.KindFileMeta, shardseal.KindDirMeta} {
		for _, e := range ents {
			if e.IsDir || shardseal.ClassifyName(e.Name) != kind {
				continue
			}
			if derr := s.inner.Delete(ctx, path.Join(container, e.Name)); derr != nil {
				return fmt.Errorf("secretdata: 删除空容器条目 %q 失败: %w", e.Name, derr)
			}
		}
	}
	for _, e := range ents {
		if !e.IsDir {
			continue
		}
		if derr := s.inner.Delete(ctx, path.Join(container, e.Name)); derr != nil {
			return fmt.Errorf("secretdata: 删除空容器子目录 %q 失败: %w", e.Name, derr)
		}
	}
	return nil
}

// writeCleanupEvidence 把落选容器树各容器的**目录 meta 解密 JSON** 落盘留证。
// 尽力而为：单个容器 meta 读取失败只记日志（不阻断清理，留证不是正确性依赖）。
func (s *SecretdataFS) writeCleanupEvidence(ctx context.Context, groupRel, container, evidenceDir string) error {
	nodes, err := s.collectContainerTree(ctx, container)
	if err != nil {
		return err
	}
	base := filepath.Join(evidenceDir, sanitizeExportSegment(groupRel), sanitizeExportSegment(path.Base(container)))
	for _, n := range nodes {
		dm, blobLen, hasFiles, found, derr := s.scanContainerDirMeta(ctx, n.container)
		if derr != nil || !found || dm == nil {
			slog.Warn("secretdata: 清理留证跳过（目录 meta 不可读）", "container", n.container, "error", derr)
			continue
		}
		rec := map[string]any{
			"group_rel":         groupRel,
			"cleanup_container": container,
			"container":         n.container,
			"sub":               n.suffix,
			"dir_meta_blob_len": blobLen,
			"has_file_meta":     hasFiles,
			"dir_meta":          dm,
		}
		b, merr := json.MarshalIndent(rec, "", " ")
		if merr != nil {
			continue
		}
		out := filepath.Join(base, sanitizeExportSegment(n.suffix)+".json")
		if mkErr := os.MkdirAll(filepath.Dir(out), 0o755); mkErr != nil {
			return mkErr
		}
		if werr := os.WriteFile(out, b, 0o600); werr != nil {
			return werr
		}
	}
	return nil
}
