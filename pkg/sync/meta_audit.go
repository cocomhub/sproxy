// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

import "context"

// MetaAuditReport 是**只读**元数据审计结果（清理墓碑 / 排查损坏前先确认元数据层健康）。
//
// 背景（2026-11-20）：清理孤儿分块后，容器里仍残留大量历史 file meta（墓碑）；
// 跑 `GC()` 前必须先确认「存活 meta 引用的分块都在、meta 可解密」，否则可能误删。
type MetaAuditReport struct {
	// Containers 是扫描的容器数。
	Containers int `json:"containers"`
	// FileMetas 是读到的 file meta blob 总数（含墓碑）。
	FileMetas int `json:"file_metas"`
	// Live 是存活文件数（非墓碑）。
	Live int `json:"live"`
	// Tombstones 是墓碑数（`Deleted=true`，可由 GC 清理）。
	Tombstones int `json:"tombstones"`
	// Unreadable 是**无法读/解密**的 file meta 数（数据损坏或密钥错误信号）。
	Unreadable int `json:"unreadable"`
	// DirMetas / DirUnreadable 是目录 meta 的总数与不可解密数。
	DirMetas      int `json:"dir_metas"`
	DirUnreadable int `json:"dir_unreadable"`
	// MissingChunks 是「存活 meta 引用的**数据分块**、但容器中不存在」的数量（**数据缺失，必须重传**）。
	MissingChunks int `json:"missing_chunks"`
	// MissingUnattributed 是「缺失但**无法归因到文件**」的分块数（所属容器不在索引 ⇒ 无法给出 rel）。
	//
	// 处置：这些块仍计入 MissingChunks（不隐藏问题），但无法生成可操作事项 ⇒ 单独计数；
	// 常见成因是三件套：索引快照漂移 / 容器不在索引（孤儿容器）/ 池容器无 owner 映射。
	MissingUnattributed int `json:"missing_unattributed"`
	// StrayMetas 是「**索引里没有对应 rel** 的存活 meta」数量（索引外/僵尸 meta）。
	//
	// 为什么单独统计（真机 2026-12-08）：这类 meta 引用的块可能确实不在盘上，但它**没有活文件归属**
	// （典型成因：历史修复留下的旧 meta 残留、索引漏登记）⇒ 若算进 MissingChunks，会把缺失
	// 「归因」到同目录的另一个健康文件上，制造**假缺失**（事项永远修不掉）。
	// 处置：先 `sclient volume refresh <卷>` 重建索引；仍出现 ⇒ 用 `volume orphans` 出清单后人工清理。
	StrayMetas int `json:"stray_metas"`
	// StraySamples 是索引外 meta 的位置样例（最多 200 条，`容器/meta 名`）——没有它就只能看到数字，
	// 运维还得自己全卷翻一遍（真机 2026-12-08 实测：报告只给数量，无法定位）。
	StraySamples []string `json:"stray_samples,omitempty"`
	// MissingParity 是缺失的**校验块**数量（只影响冗余/自愈能力，数据仍可读）。
	MissingParity int `json:"missing_parity"`
	// MissingSamples 是缺失分块的样例（最多 200 条，`容器/名字`）。
	MissingSamples []string `json:"missing_samples,omitempty"`
	// MissingOwners 是缺失分块所属**文件**的逻辑 rel（来自索引；未知则跳过）——
	// 用于定位"需要重新上传哪些文件"。
	MissingOwners []string `json:"missing_owners,omitempty"`
}

// MetaAuditor 是**可选能力接口**：只读审计卷的元数据层。
//
// 与 `OrphanAuditor` 一样，**所有透明包装器必须转发**（已纳入 `DecoratorCapabilities`
// ⇒ 漏转发编译期失败）。
type MetaAuditor interface { // NOSONAR: S8196 — 能力接口，设计保留
	AuditMeta(ctx context.Context) (MetaAuditReport, error)
}

// AssertMetaAuditor 查询 fs 是否具备「元数据审计」能力（未实现 ⇒ nil）。
func AssertMetaAuditor(fs FS) MetaAuditor {
	if fs == nil {
		return nil
	}
	if a, ok := fs.(MetaAuditor); ok {
		return a
	}
	return nil
}
