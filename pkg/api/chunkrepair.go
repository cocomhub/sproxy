// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package api

// ChunkRepairRequest 是 `POST /api/volumes/{name}/repair-chunks` 的请求体。
//
// **为什么放这里**：SDK（`pkg/client.ChunkRepairRequest`）与服务端
// （`pkg/server/chunkrepair.chunkRepairRequest`）此前**各定义一份 7 字段结构**，
// 且 tag 已经漂移（客户端 `source_url,omitempty`/`backup_dir,omitempty`，服务端无 omitempty）
// ⇒ 任何一侧加字段/改 tag 都不会被发现。集中定义后两侧只留别名，漂移在编译期暴露。
//
// 互斥语义（服务端校验，不在本包）：`source` / `source_url` / `from_parity` /
// `from_volume_copy` 只能给一个；`backup_dir` 在非 dry-run 时必填。
type ChunkRepairRequest struct {
	// Path 是**卷内 rel**（可带或不带 `<owner>/user/` 前缀；服务端按调用者 owner 归一）。
	Path string `json:"path"`
	// Source 是本机源文件路径（**只读**：只取缺失块的区间）。
	Source string `json:"source"`
	// FromVolumeCopy 表示用**卷内同内容副本**作为源（无需外部源；与 Source/SourceURL/FromParity 互斥）。
	FromVolumeCopy bool `json:"from_volume_copy,omitempty"`
	// FromParity 表示从 erasure parity 自愈（无需外部源；与 Source/SourceURL 互斥）。
	FromParity bool `json:"from_parity,omitempty"`
	// SourceURL 是远端直链（本地无原件时用）：只允许 https + 命中服务端
	// `repair_source_allow_hosts` 白名单，且必须支持区间读取（绝不整文件下载）。
	SourceURL string `json:"source_url,omitempty"`
	// BackupDir 是修复前的备份根目录（非 dry-run 时**必填**，否则服务端 400）。
	BackupDir string `json:"backup_dir,omitempty"`
	// DryRun 为 true 时只报告计划。
	DryRun bool `json:"dry_run"`
}
