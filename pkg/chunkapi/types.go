// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package chunkapi 承载**分块上传协议的线上契约类型**（init / complete / status 三个请求/响应体）。
//
// 为什么单独成包（2026-12-09 收敛）：这三个结构原先在服务端领域（`pkg/files`）与 SDK
// （`pkg/client`）各定义一份，字段/json tag 完全相同。SDK 不能直接 import `pkg/files`
// （26 个仓内依赖 ⇒ 把整条领域链拖进客户端），故按「上移到零依赖公共层」的做法放这里：
// `pkg/files` 与 `pkg/client` 两侧都只保留别名。
package chunkapi

// ChunkedInitRequest 是分块上传初始化请求体（POST /upload/init）。
//
// 从上传处理器的匿名解析结构提为**具名类型**：本族的请求契约此前两侧都是匿名结构
// （本包匿名 struct + SDK 未导出 chunkedInitRequest），无法反射比对；具名后
// `pkg/server/chunked_wire_drift_test.go` 才能把「服务端解析 ↔ SDK 构造 ↔ JS 构造」
// 三方钉在同一份字段/tag 上。字段名、顺序、tag 与提升前逐字一致（请求体契约不变）。
type ChunkedInitRequest struct {
	UploadID     string `json:"upload_id"`
	Filename     string `json:"filename"`
	TotalSize    int64  `json:"total_size"`
	ChunkSize    int64  `json:"chunk_size"`
	TotalChunks  int    `json:"total_chunks"`
	FileChecksum string `json:"file_checksum"`
	FileModTime  int64  `json:"file_mod_time"`
	Volume       string `json:"volume,omitempty"` // 显式目标卷（可选；缺省 auto 路由）
	// MetaExtra 是首次初始化即携带的自定义元数据（A/B/C 档；与单次上传 X-File-Meta-Extra
	// 头同语义，body 可装 24KiB JSON）。分块上传的产物在 complete 时随 .meta sidecar 落盘
	// （避免「先传完再补录」的窗口——解析/校验失败在此 fail-closed 报错，客户端可重试）。
	MetaExtra map[string]any `json:"meta_extra,omitempty"`
}

// ChunkedCompleteRequest 是分块上传合并完成请求体（POST /upload/complete）。
// 具名理由同 ChunkedInitRequest；字段/tag 与提升前逐字一致。
type ChunkedCompleteRequest struct {
	UploadID string `json:"upload_id"`
}

// ChunkStatusResponse 分块上传状态查询响应。
type ChunkStatusResponse struct {
	Success       bool   `json:"success"`
	UploadID      string `json:"upload_id,omitempty"`
	ReceivedCount int    `json:"received_count,omitempty"`
	TotalChunks   int    `json:"total_chunks,omitempty"`
	MissingChunks []int  `json:"missing_chunks,omitempty"`
	Completed     bool   `json:"completed,omitempty"`
	FileChecksum  string `json:"file_checksum,omitempty"`
	Filename      string `json:"filename,omitempty"`
	Message       string `json:"message,omitempty"`
	// —— 服务端写入阶段进度（进度可视化二期 T4，2026-11-10）——
	// 客户端（sdserver 进度页）轮询本接口即可展示「服务端加密 / 远端卷上传」两阶段推进，
	// 与客户端侧的「分块上传」阶段一起构成完整三段视图。全部 omitempty ⇒ **向后兼容**。
	Stage        string `json:"stage,omitempty"`
	EncryptDone  int64  `json:"encrypt_done,omitempty"`
	EncryptTotal int64  `json:"encrypt_total,omitempty"`
	RemoteDone   int64  `json:"remote_done,omitempty"`
	RemoteTotal  int64  `json:"remote_total,omitempty"`
}
