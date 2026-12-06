// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package chunkrepair

// repair.go：两条自愈路径的调用与结论判定（不含 HTTP 面）。

import (
	"context"
	"fmt"
	"strings"

	"github.com/cocomhub/sproxy/pkg/downloader"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// repairAndCheck 调 parity 修复并判定结论。
func repairAndCheck(ctx context.Context, pr registry.ChunkParityRepairer, rel, backup string) error {
	rep, err := pr.RepairChunksFromParity(ctx, rel, backup, false)
	if err != nil {
		return fmt.Errorf("从 parity 修复失败: %w", err)
	}
	return outcomeErr(rep)
}

// repairViaMetaSource 解析 meta.source_url 后修复并判定结论。
func repairViaMetaSource(ctx context.Context, mr registry.ChunkMetaSourceRepairer, rel, backup string) error {
	rep, err := mr.RepairChunksFromMetaSource(ctx, rel, backup, false, resolveDirect)
	if err != nil {
		return fmt.Errorf("按 meta 来源修复失败: %w", err)
	}
	return outcomeErr(rep)
}

// outcomeErr 把修复报告转成执行器结论（无修复或仍有残留都算失败，绝不谎报成功）。
func outcomeErr(rep registry.ChunkRepairReport) error {
	if len(rep.StillMissing) > 0 {
		return fmt.Errorf("修复后仍有 %d 个分块缺失（需从外部源重传）", len(rep.StillMissing))
	}
	if len(rep.Repaired) == 0 {
		return fmt.Errorf("没有可修复的分块（可能已被清理或能力未生效）")
	}
	return nil
}

// resolveDirect 把 meta 记录的来源地址解析成直链（要求**唯一命中**，拒绝猜）。
func resolveDirect(ctx context.Context, sourceURL string, size int64, name string) (string, error) {
	info, err := downloader.ResolveURL(ctx, sourceURL)
	if err != nil {
		return "", err
	}
	return PickResolvedDirect(info, size, name)
}

// PickResolvedDirect 从解析结果中挑出与 meta 记录**唯一匹配**的直链。
//
// 规则：①单文件结果且大小匹配（或解析器未给大小）⇒ 用它；②多文件 ⇒ 按 name 精确 + size 精确筛选，
// **恰好一条**才用；③0 条/多条 ⇒ 报错（不猜，避免修错文件）。
func PickResolvedDirect(info *downloader.ResolveInfo, size int64, name string) (string, error) {
	if info == nil {
		return "", fmt.Errorf("解析器返回空结果")
	}
	if info.URL != "" && len(info.Files) == 0 {
		return pickSingle(info, size)
	}
	hits := matchingFiles(info.Files, size, name)
	switch len(hits) {
	case 1:
		return hits[0], nil
	case 0:
		return "", fmt.Errorf("分享内没有与 meta 匹配的文件（name=%q size=%d）", name, size)
	default:
		return "", fmt.Errorf("分享内有 %d 个候选匹配（无法唯一确定，拒绝猜）", len(hits))
	}
}

// pickSingle 处理「解析结果就是单文件」的形态（大小不符即拒绝）。
func pickSingle(info *downloader.ResolveInfo, size int64) (string, error) {
	if info.Size > 0 && size > 0 && info.Size != size {
		return "", fmt.Errorf("解析结果大小不匹配（解析=%d, meta=%d）", info.Size, size)
	}
	return info.URL, nil
}

// matchingFiles 按 name+size 过滤分享内文件，返回候选直链。
func matchingFiles(files []downloader.ResolvedFile, size int64, name string) []string {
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
