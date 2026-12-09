// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package metaaudit

// meta_audit_issues.go：把「元数据审计发现的**分块缺失**」登记成事项（2026-12-04）。
//
// 真机背景：某卷 `meta-audit` 报告 `missing_chunks=28`（28 个文件的分块 blob 已不在盘上，
// 对应文件**不可读**），但该报告只出现在**手动 CLI/HTTP** 响应里：
//   - `/api/issues` 看不到「哪些文件需要重传」；
//   - 需要运维自己去翻 audit JSON 并逐个核对。
// ⇒ 审计完成时按文件登记事项（needs_human：修复只能从源重传），让清单进入既有事项面/导出。

import (
	"fmt"
	"strings"

	"github.com/cocomhub/sproxy/pkg/server/issues"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// missingChunkIssueDetailMaxSamples 限制单个事项 detail 里列出的分块样例数（防止超长）。
const missingChunkIssueDetailMaxSamples = 5

// missingChunkIssue 是一条待登记事项（纯数据，便于测试；不直接依赖 issues 包）。
type missingChunkIssue struct {
	Path   string // 逻辑文件 rel（来自审计的 MissingOwners）
	Detail string
}

// missingChunkIssues 把审计报告映射成「逐文件事项」（纯函数，可测）。
//
// 语义：
//   - 只为 `MissingOwners`（缺失分块所属的**文件**）登记；报告没有 owner 信息时不虚构路径；
//   - detail 含缺失总数 + 前 N 个分块样例 + 处置建议（从源重传）；
//   - 去重（同一文件多次出现只登记一条）。
func missingChunkIssues(rep syncpkg.MetaAuditReport) []missingChunkIssue {
	if rep.MissingChunks <= 0 || len(rep.MissingOwners) == 0 {
		return nil
	}
	samples := rep.MissingSamples
	if len(samples) > missingChunkIssueDetailMaxSamples {
		samples = samples[:missingChunkIssueDetailMaxSamples]
	}
	// 处置建议随能力演进（2026-12-05）：**先指「只补缺失块」**，再退回全量重传。
	// 此前文案只写「必须从源重传」——那是 `repair-chunks` 上线前的结论，会误导运维白传整个文件。
	detail := fmt.Sprintf("元数据审计发现 %d 个分块在盘上缺失（该文件不可读/不完整）；"+
		"分块缺失无法自愈。处置：① 有原件或直链时用 `sclient volume repair-chunks <卷>:<路径> "+
		"--source <本地原件>` 或 `--source-url <https直链>`（只补缺失块，不整文件重传，先备份）；"+
		"② 两者都没有时再从源重传该文件", rep.MissingChunks)
	if len(samples) > 0 {
		detail += "；分块样例: " + strings.Join(samples, ", ")
	}
	seen := make(map[string]struct{}, len(rep.MissingOwners))
	out := make([]missingChunkIssue, 0, len(rep.MissingOwners))
	for _, p := range rep.MissingOwners {
		p = strings.TrimSpace(p)
		if p == "" {
			continue // 无逻辑归属 ⇒ 不虚构路径（宁可少报，不可错报）
		}
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, missingChunkIssue{Path: p, Detail: detail})
	}
	return out
}

// reportMissingChunkIssues 把审计结果中的分块缺失按文件登记为事项（nil 安全）。
//
// 重试策略**随能力**（2026-12-06）：配置了自动修复（备份目录 + 卷支持 parity 自愈）时
// retryable=true（引擎自动重试，达上限转人工）；否则 needs_human（缺失无法自愈，只能外部源）。
func (s *Service) reportMissingChunkIssues(volume string, rep syncpkg.MetaAuditReport) {
	if s == nil || s.d.IssueCenter == nil {
		return
	}
	c := s.issueCenter()
	if c == nil {
		return
	}
	s.reportMissingChunkIssuesTo(c, volume, rep)
}

// issueReporter 是「登记一条存储事项」的最小能力（真实实现为 *issues.Center）。
type issueReporter interface {
	ReportStorageIssue(volume, kind, path, detail string, retryable bool)
}

// reportMissingChunkIssuesTo 是可注入 reporter 的实现（测试用；生产经 IssueCenter）。
func (s *Service) reportMissingChunkIssuesTo(c issueReporter, volume string, rep syncpkg.MetaAuditReport) {
	if c == nil {
		return
	}
	retryable := s.d.ChunkRepairEnabled != nil && s.d.ChunkRepairEnabled(volume)
	for _, it := range missingChunkIssues(rep) {
		c.ReportStorageIssue(volume, issuesKindBlobChunkMissing, it.Path, it.Detail, retryable)
	}
	// 无主缺失：数据确实缺，但**无法归因**（容器不在索引）⇒ 单独登记，指引重建索引。
	if detail, ok := unattributedDetail(rep); ok {
		c.ReportStorageIssue(volume, issuesKindBlobMissingUnattributed, unattributedIssuePath, detail, false)
	}
	// 索引外 meta（stray）：需清理的残留元信息；按卷汇总登记一条（指引 refresh/人工清理）。
	if detail, ok := strayMetaDetail(rep); ok {
		c.ReportStorageIssue(volume, issuesKindBlobStrayMeta, strayMetaIssuePath, detail, false)
	}
	// **问题消失了也要闭环**：三类卷级聚合事项（无主缺失 / 索引外 meta / parity 缺失）此前只上报、
	// 从不 resolve ⇒ 真机 2026-12-08 清理完 stray 后，审计已 `stray_metas=0` 而事项仍 needs_human，
	// 运维只能手工点掉（「做完了」与「记录做完了」脱节）。
	resolveVolumeIssueIfGone(c, volume, issuesKindBlobMissingUnattributed, unattributedIssuePath,
		rep.MissingUnattributed == 0, "审计复核：已无无法归因的缺失分块")
	resolveVolumeIssueIfGone(c, volume, issuesKindBlobStrayMeta, strayMetaIssuePath,
		rep.StrayMetas == 0, "审计复核：已无索引外 meta（已回收或索引已收录）")
	resolveVolumeIssueIfGone(c, volume, issuesKindBlobParityMissing, parityIssuePath,
		rep.MissingParity == 0, "审计复核：已无 parity 段缺失")
	// parity 缺失：数据仍可读，但**冗余没了**（§3.7.1 缺口②）。按卷汇总登记一条，
	// 避免每条文件都刷一条（parity 缺失往往是批量：整卷写入期某次列举抖动）。
	if detail, ok := parityMissingDetail(rep); ok {
		c.ReportStorageIssue(volume, issuesKindBlobParityMissing, parityIssuePath, detail, false)
	}
}

// volumeIssueResolver 是「按事项 ID 闭环」的最小能力（真实实现为 *issues.Manager）。
type volumeIssueResolver interface {
	ResolveIssue(id, note string) bool
}

// resolveVolumeIssueIfGone 在问题**已消失**时闭环对应的卷级聚合事项（幂等；不存在则无操作）。
//
// 为什么必须做：卷级聚合事项的 path 是固定占位（`(volume)/xxx`），只要上报过就一直躺在清单里，
// 直到有人手工 resolve —— 而「审计已证明问题消失」才是真正的闭环依据（不是人工点一下）。
func resolveVolumeIssueIfGone(c issueReporter, volume, kind, path string, gone bool, note string) {
	if !gone {
		return
	}
	r, ok := c.(volumeIssueResolver)
	if !ok || r == nil {
		return
	}
	r.ResolveIssue(issues.ItemID(issues.Kind(kind), volume, path), note)
}

// unattributedIssuePath 是「无主缺失」聚合事项的固定 path。
const unattributedIssuePath = "(volume)/unattributed"

// unattributedDetail 生成「无主缺失」说明（无缺失 ⇒ ok=false，不空报）。
func unattributedDetail(rep syncpkg.MetaAuditReport) (string, bool) {
	if rep.MissingUnattributed <= 0 {
		return "", false
	}
	return fmt.Sprintf("发现 %d 个分块缺失，但**所属容器不在索引**、无法归因到文件（其余 %d 个缺失可归因）。"+
		"处置：先 `sclient volume refresh <卷>` 重建索引后重跑审计；若仍无法归因，说明容器为孤儿容器，需人工核查。",
		rep.MissingUnattributed, rep.MissingChunks-rep.MissingUnattributed), true
}

// strayMetaIssuePath 是「索引外 meta」聚合事项的固定 path。
const strayMetaIssuePath = "(volume)/stray_meta"

// strayMetaDetail 生成「索引外 meta」说明（无 ⇒ ok=false，不空报）。
func strayMetaDetail(rep syncpkg.MetaAuditReport) (string, bool) {
	if rep.StrayMetas <= 0 {
		return "", false
	}
	detail := fmt.Sprintf("发现 %d 个存活 meta 在索引里没有归属（历史残留或索引漏登记）：它们引用的块**不计入**文件的缺块"+
		"（否则会把缺失错记到同目录的健康文件上）。处置：先 `sclient volume refresh <卷>` 重建索引；仍出现 ⇒ "+
		"核对后清理残留 meta（不影响任何活文件的数据）。", rep.StrayMetas)
	if len(rep.StraySamples) > 0 {
		detail += " 位置样例（容器/meta）: " + strings.Join(rep.StraySamples, ", ")
	}
	return detail, true
}

// parityIssuePath 是「卷级 parity 缺失」事项的固定 path（聚合项，非具体文件）。
const parityIssuePath = "(volume)/parity"

// parityMissingDetail 生成 parity 缺失的卷级说明（无缺失 ⇒ ok=false，不空报）。
func parityMissingDetail(rep syncpkg.MetaAuditReport) (string, bool) {
	if rep.MissingParity <= 0 {
		return "", false
	}
	return fmt.Sprintf("发现 %d 个 parity 校验段缺失：这些文件**数据仍可读**，但失去「丢 1 块可自愈」的冗余。"+
		"处置：从源重写该文件（或整文件重传）可重建 parity；若仅需数据，可暂不处理。", rep.MissingParity), true
}

// issuesKindBlobChunkMissing 与 `pkg/server/issues.KindBlobChunkMissing` 同值
// （服务器包内引用避免为单个常量引入循环/命名冲突；取值由测试锁定）。
const issuesKindBlobChunkMissing = "blob_chunk_missing"

// issuesKindBlobParityMissing 与 `pkg/server/issues.KindBlobParityMissing` 同值。
const issuesKindBlobParityMissing = "blob_parity_missing"

// issuesKindBlobStrayMeta 与 `pkg/server/issues.KindBlobStrayMeta` 同值。
const issuesKindBlobStrayMeta = "blob_stray_meta"

// issuesKindBlobMissingUnattributed 与 `pkg/server/issues.KindBlobMissingUnattributed` 同值。
const issuesKindBlobMissingUnattributed = "blob_missing_unattributed"
