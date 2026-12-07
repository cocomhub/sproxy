// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"mime"
	"net/url"

	"github.com/cocomhub/sproxy/internal/httpx"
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

// ChunkedInitResponse 分块上传初始化响应。
type ChunkedInitResponse struct {
	Success   bool   `json:"success"`
	UploadID  string `json:"upload_id,omitempty"`
	ChunkSize int64  `json:"chunk_size,omitempty"`
	Message   string `json:"message,omitempty"`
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

// formatContentDisposition 使用标准库安全地构造 Content-Disposition 头。
// 同时设置 filename（传统）和 filename*（RFC 5987）参数，以支持非 ASCII 文件名。
//
// 与 pkg/server.formatContentDisposition 同实现（该函数在 pkg/server 侧另有 4 个消费者，
// 无法随本族迁走，故此处为等价本地实现——见包文档「跨族共享的纯函数」）。
// formatContentDisposition 构造 Content-Disposition 头（RFC 6266 + RFC 5987）。
//
// **非 ASCII 文件名只发 `filename*`**（2026-12-04 实测修复）：同时传 `filename` 与
// `filename*` 时 `mime.FormatMediaType` 会把无法编码成 token 的 `filename` 改名成第二个
// `filename*` ⇒ 响应头出现**重复参数**（RFC 6266 只允许一个）；客户端「取首/取尾/整头拒绝」
// 各不相同 ⇒ 中文/日文文件名的下载名不可预测。ASCII 名仍同时给两者（老客户端兼容）。
func formatContentDisposition(filename string) string {
	if filename == "" {
		return "attachment"
	}
	params := map[string]string{"filename*": "UTF-8''" + url.PathEscape(filename)}
	if isASCIIString(filename) {
		params["filename"] = filename
	}
	return mime.FormatMediaType("attachment", params)
}

// isASCIIString 报告 s 是否全部为 ASCII（决定是否附加传统 `filename` 参数）。
func isASCIIString(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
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
	errFmtFileExists       = "文件已存在，大小: %d"
	errMsgInvalidDirPath   = "无效的目录路径"
	errMsgSrcNotExist      = "源文件不存在"
	errMsgDestExists       = "目标路径已存在"
	errMsgFileChecksum     = "文件校验失败"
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
	contentTypeOctetStream = "application/octet-stream"

	// mimeJPEG 是缩略图/变换固定输出 MIME（内建 JPEG 变换）。
	mimeJPEG = "image/jpeg"
	// trashPrefix 是回收站文件在存储根下的前缀目录。
	trashPrefix = "trash/"
)
