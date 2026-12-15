// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"github.com/cocomhub/sproxy/internal/httpx"

	"github.com/cocomhub/sproxy/pkg/api"
)

// ---- 分块族 HTTP 契约（DTO / 请求体 / 响应头工具 / 错误文案） ----
//
// 本文件是分块族的 HTTP 契约归口（响应 DTO / 请求体 / 响应头工具 / 错误文案），按**族**分文件；
// 原 `pkg/files/chunked/response.go` 平铺到此，其中子包自有的 `UploadResponse` 副本已删除——
// 通用外壳只有一份定义，在 `service.go`。
//
// 全部字段名/顺序/omitempty 与迁移前逐字一致——响应体不得变化；两侧（pkg/server 与
// pkg/files）的 JSON 形状由 `pkg/server/response_drift_test.go` 与
// `pkg/server/chunked_wire_drift_test.go` 逐字节守卫。

type ChunkedInitRequest = api.ChunkedInitRequest

type ChunkedCompleteRequest = api.ChunkedCompleteRequest

// ChunkedInitResponse 分块上传初始化响应。
type ChunkedInitResponse struct {
	Success   bool   `json:"success"`
	UploadID  string `json:"upload_id,omitempty"`
	ChunkSize int64  `json:"chunk_size,omitempty"`
	Message   string `json:"message,omitempty"`
}

type ChunkStatusResponse = api.ChunkStatusResponse

// UploadSessionInfo 是 GET /upload/sessions 列表中单个会话的信息条目。
type UploadSessionInfo struct {
	UploadID      string `json:"upload_id"`
	Filename      string `json:"filename"`
	TotalSize     int64  `json:"total_size"`
	ReceivedCount int    `json:"received_count"`
	TotalChunks   int    `json:"total_chunks"`
	FileChecksum  string `json:"file_checksum"`
	FileModTime   int64  `json:"file_mod_time"` // UnixNano, 0 = unknown
	Status        string `json:"status"`        // uploading（Completed 会话被 handler 过滤，永不返回）
}

// ChunkSessionsResponse 是 GET /upload/sessions 的响应结构。
// Sessions 永远序列化为数组（不省略为 null），便于前端遍历。
type ChunkSessionsResponse struct {
	Success  bool                `json:"success"`
	Message  string              `json:"message,omitempty"`
	Sessions []UploadSessionInfo `json:"sessions"`
}

// ChunkUploadResponse 单块上传响应。
type ChunkUploadResponse struct {
	Success     bool   `json:"success"`
	ChunkIndex  int    `json:"chunk_index"`
	ShouldRetry bool   `json:"should_retry,omitempty"`
	Message     string `json:"message,omitempty"`
}

// ChunkCompleteResponse 分块上传合并完成响应。
type ChunkCompleteResponse struct {
	Success      bool   `json:"success"`
	Filename     string `json:"filename,omitempty"`
	FileChecksum string `json:"file_checksum,omitempty"`
	Message      string `json:"message,omitempty"`
	// MismatchChunks 是全文件校验失败（temp 名内容与 file_checksum 不符）时逐分片 seek
	// 重算后的坏分片索引列表（升序）。客户端据此只重传这些分片再 complete；重传后再次
	// complete 仍失败则继续收到更新后的列表。空（nil/无此字段）表示非 mismatch 类失败。
	MismatchChunks []int `json:"mismatch_chunks,omitempty"`
	// Outcome 同单次上传：created / replaced / unchanged（重复 complete = unchanged）。
	// 与 `POST /upload` 同一枚举，客户端不需要解析中文 Message。
	Outcome string `json:"outcome,omitempty"`
}

// 错误文案与协议常量。与 pkg/server/errors.go 中同名常量的字面量一致——其中多数在
// pkg/server 侧另有消费者（无法随本族删走），故此处是等价副本（只影响文案，不破 JSON 契约；
// 迁移期多份文案的收敛记录在任务 5/6 报告的「后续项」）。
const (
	errMsgInvalidFilename  = "无效的文件名"
	errMsgFileNotFound     = "文件不存在"
	errMsgInvalidPath      = "无效的文件路径"
	errMsgOpenFileFailed   = "打开文件失败"
	errMsgFileReadFailed   = "文件读取失败"
	errMsgUploadIDNotFound = "upload_id 不存在或已过期"
	errMsgSaveFailed       = "保存文件失败"
	// errMsgUnsupportedOnVolume 是「该卷不支持该操作（能力边界）」的文案（如 0 字节文件）。
	errMsgUnsupportedOnVolume = "该卷不支持此操作（如 0 字节文件）；请改用支持该能力的卷"
	// errMsgEmptyFile 是 0 字节上传的明确拒绝文案（分块/普通两条路径共用）。
	errMsgEmptyFile      = "不支持上传 0 字节文件（请确认源文件非空）"
	errFmtFileExists     = "文件已存在，大小: %d"
	errMsgInvalidDirPath = "无效的目录路径"
	errMsgSrcNotExist    = "源文件不存在"
	errMsgDestExists     = "目标路径已存在"
	// errMsgVolumeAmbiguous 是未指定 volume 且同一路径在多个可见卷中同时存在时的 fail-closed 提示。
	errMsgVolumeAmbiguous = "该路径在多个卷中存在，请显式指定 volume"
	errMsgFileChecksum    = "文件校验失败"
	// errMsgChecksumMismatch 是上传 SHA-256 比对不一致响应文案（本地/外部卷共用，
	// Sonar S1192 收敛：此前散落 "文件 SHA-256 校验失败" 3 处）。
	errMsgChecksumMismatch = "文件 SHA-256 校验失败"
	// errMsgStatFailed 是 stat 失败响应文案（Sonar S1192 收敛：此前散落 "stat 失败" 3 处）。
	errMsgStatFailed    = "stat 失败"
	errMsgDeleteFile    = "删除文件失败"
	errMsgCreateSession = "创建上传会话失败"
	errMsgReadChunk     = "读取分块失败"
	errMsgAccessFile    = "访问文件失败"
	errMsgDedupPersist  = "dedup 存储持久化失败"
	errMsgRetryPersist  = "重试持久化失败"
	// msgServerWriteInProgress 是「无 chunked 会话的单次上传在途」时 `/upload/status?filename=` 的
	// 成功文案（进度可视化二期 T4）：与「文件已存在」完成态区分，供上层进度页识别「进行中」。
	msgServerWriteInProgress = "服务端写入进行中"

	headerContentType  = httpx.HeaderContentType
	headerFileChecksum = httpx.HeaderFileChecksum
	// headerAutoChunk 是普通上传超限（> max_upload_bytes）时 413 响应的标记头：
	// 客户端据此自动转分块上传（roadmap 2.3 P0 大文件上限演进）。
	headerAutoChunk        = httpx.HeaderAutoChunk
	contentTypeOctetStream = httpx.ContentTypeOctetStream

	// mimeJPEG 是缩略图/变换固定输出 MIME（内建 JPEG 变换）。
	mimeJPEG = "image/jpeg"
	// trashPrefix 是回收站文件在存储根下的前缀目录。
	trashPrefix = "trash/"
)
