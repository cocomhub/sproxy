// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// chunk_repair_exec.go：缺失分块事项的**自动修复编排**（2026-12-06）。
//
// 源优先级（fail-closed，逐级回退）：
//  1. **erasure parity**（无需外部源，最快）；
//  2. `meta.source_url` → 解析器 → 直链（需配置 `repair_resolve_source`）；
//  3. 都不可用 ⇒ 返回错误（引擎按退避重试，达上限转 needs_human）。
//
// 解析器用 `pkg/downloader` 的已注册解析器（如 pikpak 分享页），并要求**唯一命中**
// （分享含多个文件时按 name+size 精确匹配；不唯一 ⇒ 报错，绝不猜）。

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/cocomhub/sproxy/pkg/downloader"
	"github.com/cocomhub/sproxy/pkg/server"
	"github.com/cocomhub/sproxy/pkg/server/issues"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
	"github.com/cocomhub/sproxy/pkg/volume/secretdata"
)

// chunkRepairExecutor 构造事项执行器（注入 `issues.ExecutorDeps.RepairChunkMissing`）。
func chunkRepairExecutor(h *server.Handlers, cfg func() *server.Config) func(ctx context.Context, volume, rel string) error {
	return func(ctx context.Context, volume, rel string) error {
		c := cfg()
		if c == nil || c.RepairAutoBackupDir == "" {
			return fmt.Errorf("%w: 未配置 repair_auto_backup_dir（自动修复需先指定备份目录）", issues.ErrNotApplicable)
		}
		be := h.Volumes().External(volume)
		if be == nil {
			return fmt.Errorf("卷 %q 不存在或未装配后端", volume)
		}
		err := repairBySources(ctx, be, volume, rel, c.RepairAutoBackupDir, c.RepairResolveSource)
		if err != nil && errors.Is(err, secretdata.ErrParityRepairUnavailable) {
			// 卷未启用 erasure ⇒ 本事项对这种卷**不适用** parity 自愈，转人工（不消耗重试额度）。
			return fmt.Errorf("%w: %v", issues.ErrNotApplicable, err)
		}
		return err
	}
}

// repairBySources 按优先级挑源修复（① parity → ② meta.source_url 解析）。
func repairBySources(ctx context.Context, be registry.ExternalBackend, volume, rel, backup string,
	resolveSource bool) error {
	if pr, ok := any(be).(registry.ChunkParityRepairer); ok && pr != nil {
		if err := runParityRepair(ctx, pr, rel, backup); err == nil {
			return nil
		} else if !resolveSource {
			return err // 未开启来源解析 ⇒ parity 失败即最终结果（交引擎重试/转人工）
		}
	}
	if !resolveSource {
		return fmt.Errorf("%w: 该卷未启用 parity 自愈，且未配置 repair_resolve_source",
			secretdata.ErrParityRepairUnavailable)
	}
	mr, ok := any(be).(registry.ChunkMetaSourceRepairer)
	if !ok || mr == nil {
		return fmt.Errorf("%w: 卷 %q 的后端不支持按 meta 来源修复", secretdata.ErrParityRepairUnavailable, volume)
	}
	return runMetaSourceRepair(ctx, mr, rel, backup)
}

// runParityRepair 执行 parity 修复并复核结果（`StillMissing>0` ⇒ 错误）。
func runParityRepair(ctx context.Context, pr registry.ChunkParityRepairer, rel, backup string) error {
	rep, err := pr.RepairChunksFromParity(ctx, rel, backup, false)
	if err != nil {
		return fmt.Errorf("从 parity 修复失败: %w", err)
	}
	return repairOutcomeErr(rep)
}

// runMetaSourceRepair 解析 meta.source_url 后修复并复核。
func runMetaSourceRepair(ctx context.Context, mr registry.ChunkMetaSourceRepairer, rel, backup string) error {
	rep, err := mr.RepairChunksFromMetaSource(ctx, rel, backup, false, resolveDirectForRepair)
	if err != nil {
		return fmt.Errorf("按 meta 来源修复失败: %w", err)
	}
	return repairOutcomeErr(rep)
}

// repairOutcomeErr 把修复报告转成执行器结论（无可修或仍有缺失都算失败，绝不谎报成功）。
func repairOutcomeErr(rep registry.ChunkRepairReport) error {
	if len(rep.StillMissing) > 0 {
		return fmt.Errorf("修复后仍有 %d 个分块缺失（需从外部源重传）", len(rep.StillMissing))
	}
	if len(rep.Repaired) == 0 {
		return fmt.Errorf("没有可修复的分块（可能已被清理或能力未生效）")
	}
	return nil
}

// resolveDirectForRepair 把 meta 记录的来源地址解析成直链（要求唯一命中）。
func resolveDirectForRepair(ctx context.Context, sourceURL string, size int64, name string) (string, error) {
	info, err := downloader.ResolveURL(ctx, sourceURL)
	if err != nil {
		return "", err
	}
	return pickResolvedDirect(info, size, name)
}

// pickSingleDirect 处理「解析结果就是单文件」的形态（大小不符即拒绝）。
func pickSingleDirect(info *downloader.ResolveInfo, size int64) (string, error) {
	if info.Size > 0 && size > 0 && info.Size != size {
		return "", fmt.Errorf("解析结果大小不匹配（解析=%d, meta=%d）", info.Size, size)
	}
	return info.URL, nil
}

// collectMatchingFiles 按 name+size 过滤分享内文件，返回候选直链。
func collectMatchingFiles(files []downloader.ResolvedFile, size int64, name string) []string {
	var hits []string
	for _, f := range files {
		if f.DirectLink == "" {
			continue
		}
		if name != "" && !strings.EqualFold(f.Name, name) {
			continue
		}
		if size > 0 && f.Size > 0 && f.Size != size {
			continue
		}
		hits = append(hits, f.DirectLink)
	}
	return hits
}

// pickResolvedDirect 从解析结果中挑出与 meta 记录**唯一匹配**的直链。
//
// 匹配规则（按序）：
//  1. 解析结果是单文件（`URL` 非空且 `Files` 为空）且大小匹配（或解析器未给大小）⇒ 用它；
//  2. 多文件 ⇒ 按 name 精确 + size 精确筛选，**恰好一条**才用；
//  3. 其余情况（0 条 / 多条）⇒ 报错（不猜，避免修错文件）。
func pickResolvedDirect(info *downloader.ResolveInfo, size int64, name string) (string, error) {
	if info == nil {
		return "", fmt.Errorf("解析器返回空结果")
	}
	if info.URL != "" && len(info.Files) == 0 {
		return pickSingleDirect(info, size)
	}
	hits := collectMatchingFiles(info.Files, size, name)
	switch len(hits) {
	case 1:
		return hits[0], nil
	case 0:
		return "", fmt.Errorf("分享内没有与 meta 匹配的文件（name=%q size=%d）", name, size)
	default:
		return "", fmt.Errorf("分享内有 %d 个候选匹配（无法唯一确定，拒绝猜）", len(hits))
	}
}
