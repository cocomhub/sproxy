// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"context" //nolint:gosec // 密文块 md5（baidupcs ETag 复核/秒传基准），非安全用途
	"log/slog"
	"strings"
)

// runAuditAction 执行重复容器审计 + 待迁移规模 dry-run（只读）。
func (s *SecretdataFS) runAuditAction(ctx context.Context) {
	conflicts, err := s.AuditDuplicateContainers(ctx)
	if err != nil {
		slog.Error("secretdata: 重复容器审计失败", "error", err)
		return
	}
	conflicted := 0
	for _, c := range conflicts {
		if c.Conflicted {
			conflicted++
		}
	}
	slog.Warn("secretdata: 重复容器审计完成", "groups", len(conflicts), "conflicted", conflicted)
	if pending, already, derr := s.NormalizeContainerNames(ctx, true); derr != nil {
		slog.Error("secretdata: 容器名 dry-run 失败", "error", derr)
	} else {
		slog.Warn("secretdata: 容器名规范化 dry-run（audit）", "pending_migrate", pending, "already_deterministic", already)
	}
	for _, c := range conflicts {
		slog.Warn("secretdata: 重复容器组", "rel", c.Rel, "canonical", c.Canonical,
			"others", c.Others, "conflicted", c.Conflicted, "details", c.Details)
	}
}

// runCleanupEmptyAction 清理**空**落选容器（安全约束见 CleanupEmptyDuplicateContainers）。
// 证据（目录 meta 解密 JSON）写 `NormalizeExportDir`（同 export 的隔离结构）。
func (s *SecretdataFS) runCleanupEmptyAction(ctx context.Context) {
	evidence := strings.TrimSpace(s.opts.NormalizeExportDir)
	removed, skipped, failed, err := s.CleanupEmptyDuplicateContainers(ctx, evidence, false)
	if err != nil {
		slog.Error("secretdata: 空落选容器清理失败", "error", err)
		return
	}
	slog.Warn("secretdata: 空落选容器清理完成",
		"removed", removed, "skipped_has_files", skipped, "failed", failed, "evidence_dir", evidence)
}

// runCleanupSafeAction 清理**无争议**重复组的落选容器（争议组跳过，需人工）。
// 证据（解码文件 + 目录 meta JSON）写 `NormalizeExportDir`（同 export 的隔离结构）。
func (s *SecretdataFS) runCleanupSafeAction(ctx context.Context) {
	evidence := strings.TrimSpace(s.opts.NormalizeExportDir)
	removed, skippedConflict, err := s.CleanupNonConflictedDuplicateContainers(ctx, evidence, false)
	if err != nil {
		slog.Error("secretdata: 无争议落选容器清理失败", "error", err)
		return
	}
	slog.Warn("secretdata: 无争议落选容器清理完成",
		"removed", removed, "skipped_conflicted", skippedConflict, "evidence_dir", evidence)
}

// runCleanupSupersededMetaAction 收敛「同 rel 落选 meta」（先复核再删；单条失败可重跑续跑）。
func (s *SecretdataFS) runCleanupSupersededMetaAction(ctx context.Context) {
	rep, err := s.CleanupSupersededMetas(ctx, false)
	if err != nil {
		slog.Error("secretdata: 落选 meta 收敛失败", "error", err)
		return
	}
	slog.Warn("secretdata: 落选 meta 收敛完成",
		"groups", rep.Groups, "removed", rep.Removed, "skipped_conflict", rep.Skipped, "failed", rep.Failed)
	for _, d := range rep.Details {
		slog.Warn("secretdata: 落选 meta 收敛明细", "detail", d)
	}
}

// runExportAction 把重复容器组的落选容器解码导出到本地（供人工核对争议内容）。
func (s *SecretdataFS) runExportAction(ctx context.Context) {
	dst := strings.TrimSpace(s.opts.NormalizeExportDir)
	if dst == "" {
		dst = "dup-export"
	}
	files, bytesOut, err := s.ExportDuplicateContainers(ctx, dst)
	if err != nil {
		slog.Error("secretdata: 重复容器导出失败", "dst", dst, "error", err)
		return
	}
	slog.Warn("secretdata: 重复容器导出完成（落选容器数据已解码到本地，供人工核对）",
		"dst", dst, "files", files, "bytes", bytesOut)
}
