// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// chunked.go 是分块上/下载的**类型与选项**：请求/结果结构、选项构造器（WithChunked*）、
// 分块尺寸计算与 ShouldAutoChunk 判定。
//
// 文件分工（2026-12 拆分，纯搬移）：
//
//	chunked.go                类型、选项、尺寸计算
//	chunked_uploader.go       ChunkedUploader（单文件的块循环、重试、complete）
//	chunked_upload.go         FileClient 上传会话（init/resume/ChunkedUpload）
//	chunked_download.go       FileClient 分块下载（准备/循环/重试）
//	chunked_download_stream.go 流式写入与输出校验
package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cocomhub/sproxy/internal/size"
)

const (
	// defaultConcurrency 是**上传**默认并发（受网盘写配额限制，保守取 4）。
	defaultConcurrency = 4
	// defaultDownloadConcurrency 是**下载**默认并发（2026-10-24 实测：热路径 4→16
	// 并发使 2.1GB 下载 104.9s → 54.7s；取 8 作为默认，兼顾网盘读配额与磁盘吞吐）。
	defaultDownloadConcurrency = 8
	maxRetries                 = 3

	// UploadIDAlreadyExists 是服务端返回的特殊 upload_id 值，表示文件已存在（通过 checksum 匹配）。
	// 此值由服务端协议定义，变更需同步更新。
	UploadIDAlreadyExists = "already_exists"

	// DownloadKindCloudArchive 与服务端 download kind 保持一致（cloud_archive）。
	// 归档文件存服务端租户 archive 桶（内部桶），普通下载不开放内部桶路径访问，
	// kind 方案由服务端在归档桶内按 owner 拼接。
	DownloadKindCloudArchive = "cloud_archive"
	// DownloadKindCloudTask 与服务端 download kind 保持一致（cloud_task）。
	// 云任务原始文件存服务端租户 cloud 桶（内部桶），经 kind 由服务端校验任务
	// owner 后拼接下载（RemotePath 传 <taskID>/<file>）。
	DownloadKindCloudTask = "cloud_task"
)

// ChunkedUploadResult 表示分块上传的结果。
type ChunkedUploadResult struct {
	Success      bool   `json:"success"`
	UploadID     string `json:"upload_id"`
	Filename     string `json:"filename,omitempty"`
	FileChecksum string `json:"file_checksum,omitempty"`
	TotalChunks  int    `json:"total_chunks,omitempty"`
	Message      string `json:"message,omitempty"`
	// Outcome 是服务端给出的机器可判定成功语义（created/replaced/unchanged）；
	// 旧服务端无此字段（空串）⇒ 调用方不得当 created，也不得解析 Message。
	Outcome string `json:"outcome,omitempty"`
	// MismatchChunks 是服务端 complete 全文件校验失败后逐分片 seek 重算出的坏分片索引
	// （协议字段 mismatch_chunks，客户端据此只重传这些分片而不清空整个会话）。服务器端
	// 任务 5 起返回；旧服务端无此字段（保持省略）。
	MismatchChunks []int `json:"mismatch_chunks,omitempty"`
}

// chunkedInitRequest 分块上传初始化请求体。
type chunkedInitRequest struct {
	UploadID     string `json:"upload_id"`
	Filename     string `json:"filename"`
	TotalSize    int64  `json:"total_size"`
	ChunkSize    int64  `json:"chunk_size"`
	TotalChunks  int    `json:"total_chunks"`
	FileChecksum string `json:"file_checksum"`
	FileModTime  int64  `json:"file_mod_time"` // UnixNano
	Volume       string `json:"volume,omitempty"`
	// MetaExtra 首次初始化即携带的自定义元数据（body 可装，避免 header 24KiB 截断风险）。
	MetaExtra map[string]any `json:"meta_extra,omitempty"`
}

// chunkedCompleteRequest 分块上传完成请求体。
type chunkedCompleteRequest struct {
	UploadID string `json:"upload_id"`
}

// uploadCacheEntry 缓存文件 checksum，用于避免重复计算。
// createdAt 用于 TTL 过期淘汰，防止长时间运行后缓存无限增长。
type uploadCacheEntry struct {
	fileSize     int64
	modTime      time.Time
	fileChecksum string
	createdAt    time.Time
}

const (
	defaultMaxCacheEntries = 1000             // 默认缓存最大条目数，超过时触发过期清理
	defaultCacheTTL        = 10 * time.Minute // 默认缓存条目 TTL
)

// resumeSessionParams 是 tryResumeSession 和 initNewUploadSession 的参数结构体，
// 用于减少函数参数数量（S107）。
type resumeSessionParams struct {
	UploadID     string
	Filename     string
	LocalPath    string
	FileChecksum string
	FileSize     int64
	ChunkSize    int64
	TotalChunks  int
	Concurrency  int
	ModTime      time.Time
	MetaExtra    map[string]any // 首次 init 携带（续传会话已有则忽略）
}

// downloadChunkParams 是 downloadOneChunk 的参数结构体，用于减少函数参数数量（S107）。
type downloadChunkParams struct {
	Filename  string
	Kind      string // 下载 kind（空=普通文件；cloud_archive=归档）
	ChunkIdx  int
	ChunkSize int64
	FileSize  int64
	OutFile   *os.File
	Mu        *sync.Mutex
	Progress  *int64
	Cancel    context.CancelFunc
	Done      <-chan struct{}
	// Failed 是**失败计数共享桶**（2026-10-23）：单个 chunk 重试耗尽后记录到
	// 桶内（而非直接 p.Cancel 拖垮整个下载）——主流程收尾时对失败 chunk 单独重试，
	// 仍失败才 fail-closed 删除输出文件。外部卷大文件（4MiB chunk + 网盘慢）下，
	// 偶发超时不应让一次下载静默产出零填充损坏文件。
	Failed *sync.Map
	// Resume 是下载续传跟踪器（nil = 未启用续传）：每成功写入一块后标记完成，
	// 使 sidecar 位图可用于跨调用断点续传。
	Resume *downloadResume
	// ExpectChecksum 是本轮下载期望的远端整文件 sha256（空 = 未知）：每个分块响应都
	// 携带 X-File-Checksum，与期望不符 ⇒ 文件在传输中被换，立即中止并由上层从零重下。
	ExpectChecksum string
	// Changed 是「远端文件已变化」共享标记（所有分块共用）：置位后中止整轮下载。
	Changed *atomic.Bool
}

// tryResumeResult 是 tryResumeSession 的返回值类型，用于替代三返回值模式。
type tryResumeResult struct {
	result         *ChunkedUploadResult
	serverUploadID string // 服务端返回的完整 session id（可能带 owner 前缀）；空表示沿用 p.UploadID
	shouldContinue bool
	err            error
}

// calcChunkSize 根据文件大小自适应计算分块大小。
// preferred 为首选分块大小（默认 4 MiB），maxChunk 为最大限制（默认 64 MiB）。
func calcChunkSize(fileSize, preferred, maxChunk int64) int64 {
	if maxChunk <= 0 {
		maxChunk = size.DefaultMaxChunkSize
	}
	if preferred <= 0 {
		preferred = size.DefaultChunkSize
	}
	chunkSize := min(preferred, maxChunk)
	if fileSize > 0 {
		for chunkSize < maxChunk {
			if chunkSize > math.MaxInt64/512 {
				chunkSize = maxChunk
				break
			}
			if chunkSize*512 >= fileSize {
				break
			}
			chunkSize *= 2
			if chunkSize > maxChunk {
				chunkSize = maxChunk
				break
			}
		}
	}
	return chunkSize
}

// generateUploadID 根据文件元数据生成确定性的 upload_id。
func generateUploadID(filename string, fileSize int64, modTime time.Time, fileChecksum string) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%s|%d|%d|%s", filename, fileSize, modTime.UnixNano(), fileChecksum)
	return hex.EncodeToString(h.Sum(nil))[:32]
}
