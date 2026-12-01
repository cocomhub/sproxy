// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// chunked_uploader.go 承载 **ChunkedUploader**：单文件分块上传的块循环、并发控制、
// 失败重试、临时文件缺失处理与 complete 幂等。
package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cocomhub/sproxy/internal/shortid"
)

// ChunkedUploader 封装分块上传的并发控制和进度追踪。
type ChunkedUploader struct {
	client      *FileClient
	chunkSize   int64
	concurrency int
	fileSize    int64
	totalChunks int
	filePath    string
	filename    string
	uploadID    string // 当前会话 upload_id（re-init 后会被替换；经 uploadIDMu 保护读写）
	checksum    string
	failed      atomic.Bool
	mu          sync.Mutex
	progress    int64

	// 自动重新 init（CHUNK C-2 客户端自愈）所需字段：
	//   - baseInitID 是**原始确定性 upload_id**（generateUploadID 结果，re-init 时基于它派生新 id）；
	//   - fileModTime 是 init 请求需要的文件修改时间；
	//   - reinitOnce 保证整个上传最多触发一次自动 re-init；
	//   - needFullReupload 置位后 run() 会基于**新会话**全量重传所有分块
	//     （旧会话已成功的分块在新会话中不存在，必须重传）；
	//   - uploadIDMu 保护 uploadID 的并发读写（多个 chunk goroutine + complete 并发访问）。
	baseInitID       string
	fileModTime      time.Time
	reinitOnce       sync.Once
	needFullReupload atomic.Bool
	uploadIDMu       sync.RWMutex
}

// chunkedUploaderOpts 是 newChunkedUploader 的参数集合，用于减少函数参数数量（go:S107）。
type chunkedUploaderOpts struct {
	client      *FileClient
	filePath    string
	uploadID    string
	chunkSize   int64
	fileSize    int64
	totalChunks int
	checksum    string
	filename    string
	concurrency int
	modTime     time.Time
}

// newChunkedUploader 创建分块上传器。
func newChunkedUploader(opts chunkedUploaderOpts) *ChunkedUploader {
	return &ChunkedUploader{
		client:      opts.client,
		chunkSize:   opts.chunkSize,
		concurrency: opts.concurrency,
		fileSize:    opts.fileSize,
		totalChunks: opts.totalChunks,
		filePath:    opts.filePath,
		filename:    opts.filename,
		uploadID:    opts.uploadID,
		checksum:    opts.checksum,
		baseInitID:  opts.uploadID,
		fileModTime: opts.modTime,
	}
}

// getUploadID 返回当前会话 upload_id（uploadIDMu 保护；re-init 后返回新会话 id）。
func (u *ChunkedUploader) getUploadID() string {
	u.uploadIDMu.RLock()
	defer u.uploadIDMu.RUnlock()
	return u.uploadID
}

// setUploadID 更新当前会话 upload_id（仅 re-init 路径调用）。
func (u *ChunkedUploader) setUploadID(id string) {
	u.uploadIDMu.Lock()
	u.uploadID = id
	u.uploadIDMu.Unlock()
}

// completeMaxAttempts 是 complete 遇 mismatch_chunks 后的最大重试次数。
// 每次重试只重传上次报告的分片；若服务端持续报告新 mismatch（临时文件被并发破坏等），
// 达到上限后返回错误（含最后一次报告的 mismatch 分片，调用方决策）。
const completeMaxAttempts = 3

// run 执行分块上传循环：先上传指定索引列表的分块，再 complete。若 complete 返回
// mismatch_chunks，仅重传这些分片后再次 complete（有界重试）。
func (u *ChunkedUploader) run(ctx context.Context, chunkIndices []int) (*ChunkedUploadResult, error) {
	if u.concurrency <= 0 {
		u.concurrency = 1
	}
	u.uploadChunkIndices(ctx, chunkIndices)
	u.reuploadIfNeeded(ctx)
	lastResult, err := u.completeWithRetry(ctx)
	if err != nil {
		return nil, err
	}
	u.client.logger.InfoContext(ctx, "分块上传完成", "file_name", u.filename,
		"checksum", shortid.ShortHash(u.checksum))
	return lastResult, nil
}

// reuploadIfNeeded 会话缺少在途临时文件触发自动 re-init 后，新会话 bitmap 全空 ⇒
// 必须全量重传（旧会话已成功的分块在新会话中不存在）。needFullReupload 由
// handleTempMissing 置位。
func (u *ChunkedUploader) reuploadIfNeeded(ctx context.Context) {
	if !u.needFullReupload.Load() || u.failed.Load() {
		return
	}
	u.client.logger.WarnContext(ctx, "重新初始化后全量重传所有分块",
		"file_name", u.filename, "total_chunks", u.totalChunks)
	all := make([]int, u.totalChunks)
	for i := range all {
		all[i] = i
	}
	u.uploadChunkIndices(ctx, all)
}

// completeWithRetry 先 complete，遇 mismatch_chunks 仅重传这些分片后再次 complete；
// 有界重试（completeMaxAttempts 次）。返回成功结果或终态错误。
func (u *ChunkedUploader) completeWithRetry(ctx context.Context) (*ChunkedUploadResult, error) {
	var lastResult *ChunkedUploadResult
	for range completeMaxAttempts {
		if u.failed.Load() {
			return nil, fmt.Errorf("上传失败：部分分块上传失败，可使用 --resume 续传")
		}
		completeResult, err := u.completeOnce(ctx)
		if err != nil {
			return nil, err
		}
		lastResult = completeResult
		if completeResult.Success {
			break
		}
		if len(completeResult.MismatchChunks) == 0 {
			// 非 mismatch 类失败（会话过期/校验失败等）→ 直接失败，不盲目重传。
			return nil, fmt.Errorf("文件合并失败: %s", completeResult.Message)
		}
		// mismatch：只重传服务端报告的分片（seek 覆盖），再 complete。
		u.client.logger.WarnContext(ctx, "complete 返回 mismatch，重传坏分片",
			"upload_id", shortid.ShortHash(u.getUploadID()), "mismatch", completeResult.MismatchChunks)
		u.uploadChunkIndices(ctx, completeResult.MismatchChunks)
	}
	if lastResult == nil || !lastResult.Success {
		if lastResult != nil && len(lastResult.MismatchChunks) > 0 {
			return nil, fmt.Errorf("分块上传未完成：仍有 %d 个分片校验失败（已达重试上限）: %s",
				len(lastResult.MismatchChunks), lastResult.Message)
		}
		return nil, fmt.Errorf("文件合并失败")
	}
	return lastResult, nil
}

// uploadChunkIndices 把指定分片索引列表经并发池上传（失败经 uploadChunkWithRetry 退避重试）。
// failed 置位后跳过剩余分片。
func (u *ChunkedUploader) uploadChunkIndices(ctx context.Context, chunkIndices []int) {
	if len(chunkIndices) == 0 {
		return
	}
	sem := make(chan struct{}, u.concurrency)
	var wg sync.WaitGroup

	taskCh := make(chan int, len(chunkIndices))
	for _, idx := range chunkIndices {
		taskCh <- idx
	}
	close(taskCh)

	for idx := range taskCh {
		if u.failed.Load() {
			break
		}
		sem <- struct{}{}
		wg.Add(1)
		go func(chunkIdx int) {
			defer wg.Done()
			defer func() { <-sem }()
			u.uploadChunkWithRetry(ctx, chunkIdx)
		}(idx)
	}
	wg.Wait()
}

// completeOnce 发送一次 /upload/complete 并解析响应（含 mismatch_chunks）。
//
// I-1（任务 6）：协议层统一「先读响应体再判状态」——无论状态码是否 2xx，都先读响应体
// 解析 JSON；解析出 MismatchChunks 即返回结果（哪怕 success=false），绝不因非 JSON body
// 或传输层把非 2xx 提早判错而丢失 MismatchChunks。非 JSON body（旧服务端/代理 500 纯文本）
// 才返回携带 body 文本的确定性错误，调用方可判错决策。
func (u *ChunkedUploader) completeOnce(ctx context.Context) (*ChunkedUploadResult, error) {
	completeBody, _ := json.Marshal(chunkedCompleteRequest{UploadID: u.getUploadID()})
	// **complete 跳过客户端级超时（2026-10-23 实测）**：服务端 complete 触发 staging→
	// 网盘转存（大文件 8-10 分钟），默认 300s 客户端超时会让请求先断而服务端仍在写。
	// 走正常 doRequest 装配（签名/认证/追踪全保留），仅由 ctx 标记跳过 Client.Timeout。
	resp, err := u.client.doRequest(WithNoClientTimeout(ctx), "POST", "/upload/complete",
		bytes.NewReader(completeBody), http.Header{
			headerContentType: {"application/json"},
		})
	if err != nil {
		return nil, fmt.Errorf("完成上传请求失败: %w", err)
	}
	defer resp.Body.Close()

	// 先读限长 body（防恶意超大响应），再尝试 JSON 解析。若解析成功——即便 status 非 2xx
	// 或 success=false——也返回结果，让调用方（run）基于 Success/MismatchChunks/Message
	// 决策，而不是在此判定错误（否则 mismatch 信息丢失）。
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var completeResult ChunkedUploadResult
	if json.Unmarshal(raw, &completeResult) == nil {
		// 解析成功：返回结果（MismatchChunks/Message 均保留）。
		return &completeResult, nil
	}
	// 非 JSON body：确定性错误，Message 携带原始 body（截断），供调用方判错。
	msg := strings.TrimSpace(string(raw))
	if len(msg) > 512 {
		msg = msg[:512] + "..."
	}
	if msg == "" {
		msg = "空响应体"
	}
	return &completeResult, fmt.Errorf("解析 complete 响应失败（HTTP %d）: %s", resp.StatusCode, msg)
}

// uploadChunkWithRetry 在 goroutine 中执行分块上传，包含重试逻辑。
// 成功时直接返回；失败且需要重试时继续重试循环；非重试错误或重试耗尽时标记 failed。
func (u *ChunkedUploader) uploadChunkWithRetry(ctx context.Context, chunkIdx int) {
	for range maxRetries {
		if u.failed.Load() {
			return
		}

		if u.uploadChunk(ctx, chunkIdx) {
			return
		}
		if u.failed.Load() {
			return
		}
	}
	u.client.logger.WarnContext(ctx, "chunk 重试耗尽", "chunk_index", chunkIdx,
		"upload_id", shortid.ShortHash(u.getUploadID()))
	u.failed.Store(true)
}

// uploadChunk 执行一个分块的完整上传流程（打开文件、读取、构建请求、发送、解析响应）。
// 返回 true 表示上传成功，false 表示需要重试（对于不可重试的错误，内部调用 u.failed.Store(true)）。
func (u *ChunkedUploader) uploadChunk(ctx context.Context, chunkIdx int) bool {
	f, err := u.openAndSeekChunk(chunkIdx)
	if err != nil {
		u.client.logger.WarnContext(ctx, "chunk 打开文件失败", "chunk_index", chunkIdx,
			"upload_id", shortid.ShortHash(u.getUploadID()), "file", u.filePath, "error", err)
		return false
	}

	offset := int64(chunkIdx) * int64(u.chunkSize)
	chunkData := make([]byte, u.chunkSize)
	n, readErr := io.ReadFull(f, chunkData)
	f.Close()
	if readErr != nil && readErr != io.ErrUnexpectedEOF && readErr != io.EOF {
		u.client.logger.WarnContext(ctx, "chunk 读取失败", "chunk_index", chunkIdx,
			"upload_id", shortid.ShortHash(u.getUploadID()), "offset", offset, "error", readErr)
		return false
	}
	chunkData = chunkData[:n]

	// 计算分块 SHA-256
	chunkHash := sha256.Sum256(chunkData)
	chunkChecksum := hex.EncodeToString(chunkHash[:])

	// 构造 multipart 请求
	body, ct, err := u.buildChunkRequest(ctx, chunkIdx, chunkData, chunkChecksum)
	if err != nil {
		u.client.logger.WarnContext(ctx, "chunk 构建请求失败", "chunk_index", chunkIdx,
			"upload_id", shortid.ShortHash(u.getUploadID()), "error", err)
		return false
	}

	success, shouldRetry, statusCode, message := u.sendChunkRequest(ctx, chunkIdx, body, ct)
	if success {
		u.mu.Lock()
		u.progress += int64(n)
		progress := u.progress
		u.mu.Unlock()

		if u.client.progressFn != nil {
			u.client.progressFn("上传", progress, u.fileSize)
		}
		u.client.logger.DebugContext(ctx, "chunk 上传成功", "chunk_index", chunkIdx, "checksum", shortid.ShortHash(chunkChecksum))
		return true
	}

	if !shouldRetry {
		// 非重试错误（如 upload_id 过期），标记失败
		u.client.logger.WarnContext(ctx, "chunk 非重试错误", "chunk_index", chunkIdx,
			"upload_id", shortid.ShortHash(u.getUploadID()), "status", statusCode,
			"message", message)
		u.failed.Store(true)
		return false
	}

	// 会话缺少在途临时文件（CHUNK C-2）：服务端返回 500 + should_retry + 该文案，
	// 意味着当前会话无法修复（旧磁盘遗留/篡改 ⇒ TempPath 为空）。客户端自愈：
	// 自动重新 init（新 upload_id 派生自原始确定性 id）并标记全量重传。
	// 返回 false 且不置 failed，让 uploadChunkWithRetry 的重试循环用新会话继续。
	if strings.Contains(message, "缺少在途临时文件") {
		u.handleTempMissing(ctx)
	}
	return false
}

// handleTempMissing 处理「会话缺少在途临时文件」：自动重新 init 一个**新会话**。
//
// 为什么必须用新 upload_id（而非原始确定性 id）：服务端 init 按 id 复用未完成会话
// （GetOrCreateSession，元数据一致即复用）⇒ 原始 id 会复用同一个坏会话 ⇒ 死循环。
// 派生新 id（原确定性 id + "-reinit"）⇒ 服务端建新会话（新 TempPath）⇒ 可修复。
// 旧坏会话在服务端占用的预留由 TTL 清理（罕见场景，可接受）。
//
// 整个上传最多触发一次（reinitOnce）；re-init 失败 ⇒ 标记 failed（重试循环随后退出）。
func (u *ChunkedUploader) handleTempMissing(ctx context.Context) {
	u.reinitOnce.Do(func() {
		u.client.logger.WarnContext(ctx, "chunk 会话缺少在途临时文件，自动重新初始化",
			"file_name", u.filename, "old_upload_id", shortid.ShortHash(u.getUploadID()))

		newID := u.baseInitID + "-reinit"
		serverUploadID, newChunkSize, newTotalChunks, err := u.client.initNewUploadSession(ctx, resumeSessionParams{
			UploadID:     newID,
			Filename:     u.filename,
			FileChecksum: u.checksum,
			FileSize:     u.fileSize,
			ChunkSize:    u.chunkSize,
			TotalChunks:  u.totalChunks,
			ModTime:      u.fileModTime,
		})
		if err != nil {
			u.client.logger.ErrorContext(ctx, "自动重新初始化失败", "file_name", u.filename, "error", err)
			u.failed.Store(true)
			return
		}
		if newTotalChunks == -1 {
			// 文件已存在（幂等命中）：等价成功。
			u.client.logger.InfoContext(ctx, "重新初始化时发现文件已存在", "file_name", u.filename)
			u.failed.Store(false)
			return
		}
		u.setUploadID(serverUploadID)
		if newChunkSize != u.chunkSize {
			u.chunkSize = newChunkSize
			u.totalChunks = newTotalChunks
		}
		// 新会话 bitmap 全空 ⇒ 必须全量重传（旧会话已成功的分块在新会话中不存在）。
		u.needFullReupload.Store(true)
		u.client.logger.WarnContext(ctx, "已重新初始化新会话，将全量重传",
			"file_name", u.filename, "new_upload_id", shortid.ShortHash(serverUploadID),
			"total_chunks", u.totalChunks)
	})
}

// openAndSeekChunk 打开文件并寻道到指定分块的偏移位置。
func (u *ChunkedUploader) openAndSeekChunk(index int) (*os.File, error) {
	offset := int64(index) * int64(u.chunkSize)
	f, err := os.Open(u.filePath)
	if err != nil {
		return nil, err
	}
	if _, err = f.Seek(offset, io.SeekStart); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// buildChunkRequest 构建分块上传的 multipart 请求体，返回 body reader 和 Content-Type。
// 使用 io.Pipe 流式构建，避免 bytes.Buffer 完整副本，降低大文件上传时的内存峰值。
// 对于 4 并发 × 64 MiB 的极端场景，此优化可消除 ~260 MiB 的额外内存分配。
func (u *ChunkedUploader) buildChunkRequest(ctx context.Context, chunkIdx int, chunkData []byte, chunkChecksum string) (io.Reader, string, error) {
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)

	go func() {
		defer pw.Close()
		defer mw.Close()
		streamChunkMultipart(ctx, pw, mw, chunkIdx, chunkData, chunkChecksum, u.getUploadID)
	}()

	return pr, mw.FormDataContentType(), nil
}

// streamChunkMultipart 在 io.Pipe 写侧构建分块 multipart 体（upload_id/chunk_index/
// chunk_checksum 字段 + form file 数据段）。任一阶段 ctx 取消或写入失败即关闭 pw。
func streamChunkMultipart(ctx context.Context, pw *io.PipeWriter, mw *multipart.Writer, chunkIdx int, chunkData []byte, chunkChecksum string, getUploadID func() string) {
	if chunkPipeAborted(ctx, pw) {
		return
	}
	fields := []struct{ k, v string }{
		{"upload_id", getUploadID()},
		{"chunk_index", strconv.Itoa(chunkIdx)},
		{"chunk_checksum", chunkChecksum},
	}
	for _, f := range fields {
		if !writeChunkField(ctx, pw, mw, f.k, f.v) {
			return
		}
	}
	if chunkPipeAborted(ctx, pw) {
		return
	}
	writeChunkFormFile(ctx, pw, mw, chunkIdx, chunkData)
}

// chunkPipeAborted 检查 ctx 是否已取消，是则关闭 pw 并返回 true。
func chunkPipeAborted(ctx context.Context, pw *io.PipeWriter) bool {
	select {
	case <-ctx.Done():
		pw.CloseWithError(ctx.Err())
		return true
	default:
		return false
	}
}

// writeChunkField 写入一个 multipart 文本字段；失败时关闭 pw 返回 false。
func writeChunkField(ctx context.Context, pw *io.PipeWriter, mw *multipart.Writer, field, value string) bool {
	if chunkPipeAborted(ctx, pw) {
		return false
	}
	if err := mw.WriteField(field, value); err != nil {
		pw.CloseWithError(fmt.Errorf("写入 %s: %w", field, err))
		return false
	}
	return true
}

// writeChunkFormFile 写入分块数据段（异步写 + ctx 取消时可中断）。
func writeChunkFormFile(ctx context.Context, pw *io.PipeWriter, mw *multipart.Writer, chunkIdx int, chunkData []byte) {
	if chunkPipeAborted(ctx, pw) {
		return
	}
	part, err := mw.CreateFormFile("chunk", fmt.Sprintf("%05d.chunk", chunkIdx))
	if err != nil {
		pw.CloseWithError(fmt.Errorf("创建 form file: %w", err))
		return
	}
	errCh := make(chan error, 1)
	go func() {
		_, werr := part.Write(chunkData)
		errCh <- werr
	}()
	select {
	case <-ctx.Done():
		pw.CloseWithError(ctx.Err())
	case werr := <-errCh:
		if werr != nil {
			pw.CloseWithError(fmt.Errorf("写入 form part: %w", werr))
		}
	}
}

// sendChunkRequest 发送分块上传请求并解析响应，返回 success、shouldRetry、statusCode、message。
func (u *ChunkedUploader) sendChunkRequest(ctx context.Context, chunkIdx int, body io.Reader, contentType string) (success, shouldRetry bool, statusCode int, message string) {
	headers := make(http.Header)
	headers.Set(headerContentType, contentType)

	chunkResp, err := u.client.doRequest(ctx, "POST", "/upload/chunk", body, headers)
	if err != nil {
		u.client.logger.WarnContext(ctx, "chunk 上传请求失败", "chunk_index", chunkIdx,
			"upload_id", shortid.ShortHash(u.getUploadID()), "error", err)
		// doRequest 失败时关闭 body reader（io.Pipe），避免 buildChunkRequest 的
		// goroutine 在 pipe 写入时阻塞泄漏
		if closer, ok := body.(io.Closer); ok {
			closer.Close()
		}
		return false, true, 0, ""
	}
	defer chunkResp.Body.Close()

	var chunkResult struct {
		Success     bool   `json:"success"`
		ShouldRetry bool   `json:"should_retry"`
		Message     string `json:"message"`
	}
	if decodeErr := json.NewDecoder(io.LimitReader(chunkResp.Body, 1<<20)).Decode(&chunkResult); decodeErr != nil {
		u.client.logger.WarnContext(ctx, "chunk 响应解析失败", "chunk_index", chunkIdx,
			"upload_id", shortid.ShortHash(u.getUploadID()), "status", chunkResp.StatusCode,
			"error", decodeErr)
		return false, true, chunkResp.StatusCode, ""
	}

	return chunkResult.Success, chunkResult.ShouldRetry, chunkResp.StatusCode, chunkResult.Message
}
