// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package chunkrepair

// repair.go：两条自愈路径的调用与结论判定（不含 HTTP 面）。

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	"github.com/cocomhub/sproxy/pkg/downloader"
	"github.com/cocomhub/sproxy/pkg/server/issues"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
	"github.com/cocomhub/sproxy/pkg/volume/secretdata"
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
//
// 账号区直链（转存后取直链）由后端自行选用：`ChunkMetaSourceRepairer` 实现方（secretdata）
// 在 Options 里注入了 `RepairAccountLinkResolver` 时会**优先**走账号区（匿名直链仅 56.9%）。
func repairViaMetaSource(ctx context.Context, mr registry.ChunkMetaSourceRepairer, rel, backup string) error {
	rep, err := mr.RepairChunksFromMetaSource(ctx, rel, backup, false, resolveDirect)
	if err != nil {
		return wrapMetaSourceErr(err)
	}
	return outcomeErr(rep)
}

// wrapMetaSourceErr 把「按 meta 来源修复」的错误分流成执行器结论。
//
// **不适用 ≠ 失败**：v1 随机档无法复现同名同字节密文（`ErrReencryptUnsupported`），再重试一千次
// 也不会成功 ⇒ 立即 `issues.ErrNotApplicable` 转人工（不消耗额度、不占 tick 预算），
// 文案里已带收尾路径（整文件重写）。其余错误保持「失败」语义（退避重试）。
func wrapMetaSourceErr(err error) error {
	if errors.Is(err, shardseal.ErrReencryptUnsupported) {
		return fmt.Errorf("%w: %w", issues.ErrNotApplicable, err) // 双 %w：既判「不适用」又保留原始原因
	}
	if errors.Is(err, secretdata.ErrSourceGone) {
		// 来源已失效（分享下架/删除）⇒ 换链/重试都无用，转人工换源。
		return fmt.Errorf("%w: %w", issues.ErrNotApplicable, err)
	}
	if errors.Is(err, secretdata.ErrRemoteSourceTruncated) {
		// 源数据被截断（CDN 只开放部分字节）⇒ 换链/重试都不会成功，立即转人工换源。
		return fmt.Errorf("%w: %w", issues.ErrNotApplicable, err)
	}
	return fmt.Errorf("按 meta 来源修复失败: %w", err)
}

// outcomeErr 把修复报告转成执行器结论。
//
// 判定（真机 2026-12-07 修正）：
//   - 仍有残留 ⇒ 失败（需外部重传）；
//   - **一个都不缺失**（`Missing` 为空）⇒ **成功**：事项已不成立（此前的审计快照过期/分块已被清理），
//     继续报失败会让一条僵尸事项把 tick 预算永远占住；
//   - 有缺失但一个也没修成 ⇒ 失败（绝不谎报成功）。
func outcomeErr(rep registry.ChunkRepairReport) error {
	if len(rep.StillMissing) > 0 {
		return fmt.Errorf("修复后仍有 %d 个分块缺失（需从外部源重传）", len(rep.StillMissing))
	}
	if len(rep.Missing) == 0 {
		return nil // 复核发现已无缺失 ⇒ 事项闭环
	}
	if len(rep.Repaired) == 0 {
		return fmt.Errorf("没有可修复的分块（缺失 %d 个，可能已被清理或能力未生效）", len(rep.Missing))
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

// matchingFiles 在分享内挑候选直链。判据顺序（2026-12-06 真机修正）：
//
//  1. **size 唯一命中优先**：size 由 meta 记录、内容派生、实际唯一；真机实测 meta 里存的是
//     **归档后的展示名**（`EXAMPLE-035 ….avi`），而分享内是**原始名**（`…/EXAMPLE-035.avi`）
//     ⇒ 严格按 name 匹配会 0 命中，自动修复永远失败。
//  2. size 命中不唯一（或未给 size）⇒ 再按 name（大小写不敏感，允许只比 basename）。
//
// 0 条 / 多条仍报错（拒绝猜）。
func matchingFiles(files []downloader.ResolvedFile, size int64, name string) []string {
	if size > 0 {
		var bySize []string
		for _, f := range files {
			if f.DirectLink != "" && f.Size == size {
				bySize = append(bySize, f.DirectLink)
			}
		}
		if len(bySize) == 1 {
			return bySize
		}
		if len(bySize) > 1 {
			files = filterBySize(files, size) // 继续用 name 在等大候选里挑
		}
	}
	return byName(files, name)
}

// filterBySize 只保留 size 相等的条目。
func filterBySize(files []downloader.ResolvedFile, size int64) []downloader.ResolvedFile {
	out := make([]downloader.ResolvedFile, 0, len(files))
	for _, f := range files {
		if f.Size == size {
			out = append(out, f)
		}
	}
	return out
}

// byName 按 name（大小写不敏感；允许只比 basename）过滤出直链。
func byName(files []downloader.ResolvedFile, name string) []string {
	var hits []string
	for _, f := range files {
		if f.DirectLink == "" {
			continue
		}
		if name != "" && !nameMatches(f.Name, name) {
			continue
		}
		hits = append(hits, f.DirectLink)
	}
	return hits
}

// nameMatches 比较分享内名与 meta 名：忽略大小写，且允许任一方只比 basename
// （分享常带一层目录前缀 `…/EXAMPLE-035.avi`）。
func nameMatches(shareName, metaName string) bool {
	if strings.EqualFold(shareName, metaName) {
		return true
	}
	sb := shareName
	if i := strings.LastIndex(sb, "/"); i >= 0 {
		sb = sb[i+1:]
	}
	mb := metaName
	if i := strings.LastIndex(mb, "/"); i >= 0 {
		mb = mb[i+1:]
	}
	return strings.EqualFold(sb, mb)
}
