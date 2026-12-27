// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// chunked_upload.go 承载 **FileClient 的上传会话**：校验和计算、断点续传判定、
// initNewUploadSession 与对外入口 ChunkedUpload。
package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/internal/httpx"

	"github.com/cocomhub/sproxy/internal/shortid"
	"github.com/cocomhub/sproxy/internal/size"
)

// calcFileChecksum 计算文件的 SHA-256 checksum，同时处理缓存。
// 与 calculateChecksum（无缓存，位于 client.go）不同，此函数使用 TTL 过期清理的缓存机制。
// 返回校验和、是否从缓存获取、错误。
//
// 缓存策略：使用 TTL 过期 + 每次 Store 触发清理的主动淘汰机制。
//   - 缓存命中时检查 mtime+size 和 TTL（懒清理），过期则重新计算
//   - 写入缓存时 Range 清理过期条目
//
// 选择在 Store 时 Range 清理而非后台 goroutine，避免 goroutine 生命周期管理
// 注意：sync.Map 无内置 Len()，无法精确控制条目数上限。
// 当前方案通过 TTL 过期 + 每次 Store 触发清理来防止缓存无限增长。
// 对于 maxCacheEntries=1000 的默认值，即使有少量偏差，内存开销也可控。
//   - 选择此方案而非纯懒清理：纯懒清理在 SDK 长时间运行场景下，不命中的条目
//     永不清除，导致内存泄漏。主动淘汰确保内存上限可预测。
//   - 选择此方案而非后台 goroutine 定期清理：避免 goroutine 生命周期管理，
//     且 Range 清理只在写入时触发，对正常上传路径无额外开销。
func (c *FileClient) calcFileChecksum(localPath string, file *os.File, fileSize int64, modTime time.Time) (string, bool, error) {
	absPath, err := filepath.Abs(localPath)
	if err != nil {
		return "", false, fmt.Errorf("计算绝对路径失败: %w", err)
	}
	if cached, ok := c.uploadCache.Load(absPath); ok {
		entry, ok := cached.(*uploadCacheEntry)
		switch {
		case !ok:
			c.uploadCache.Delete(absPath)
		case time.Since(entry.createdAt) > c.cacheTTL:
			c.uploadCache.Delete(absPath)
			c.logger.Debug("checksum 缓存过期", "file_path", localPath)
		case entry.fileSize == fileSize && entry.modTime.Equal(modTime):
			c.logger.Debug("checksum 缓存命中", "file_path", localPath)
			return entry.fileChecksum, true, nil
		}
	}

	h := sha256.New()
	if _, err := io.Copy(h, file); err != nil {
		return "", false, fmt.Errorf("计算 SHA-256 失败: %w", err)
	}
	fileChecksum := hex.EncodeToString(h.Sum(nil))
	// 主动淘汰：使用 atomic.Int64 计数器，每 Store 10 次触发一次 Range 清理，
	// 避免每次 Store 都 O(n) 遍历全表。
	// 注意：并发写入时 Range 可能遗漏极少数条目，但足以触发清理
	const cacheCleanInterval = 10
	if c.cacheCleanCounter.Add(1)%cacheCleanInterval == 0 {
		var entryCount int
		c.uploadCache.Range(func(k, v any) bool {
			entry := v.(*uploadCacheEntry) //nolint:errcheck
			if time.Since(entry.createdAt) > c.cacheTTL {
				c.uploadCache.Delete(k)
				return true
			}
			entryCount++
			if c.maxCacheEntries > 0 && entryCount > c.maxCacheEntries {
				c.uploadCache.Delete(k)
			}
			return true
		})
	}

	c.uploadCache.Store(absPath, &uploadCacheEntry{
		fileSize:     fileSize,
		modTime:      modTime,
		fileChecksum: fileChecksum,
		createdAt:    time.Now(),
	})
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", false, fmt.Errorf("重置文件指针失败: %w", err)
	}
	c.logger.Debug("文件 SHA-256 计算完毕", "file_path", localPath, "checksum", shortid.ShortHash(fileChecksum))
	return fileChecksum, false, nil
}

// conflictHint 为「目标路径已存在同名文件」的 409 补一句**可操作**的指引。
//
// 背景（2026-11-27）：服务端对同名不同内容按策略拒绝（显式指名卷的 AD-4 卷唯一性查重恒拒；
// 自动路由下 versioning 关闭也拒）。客户端**刻意不自动删除**旧文件后重传——删除不可逆，
// 而"覆盖"与"改名"是两种意图，SDK 不该替调用方猜。这里只把下一步写清楚：
// 由调用方显式删除或改名，或让服务端开启 versioning（versioning 下覆盖会先备份旧版本）。
func conflictHint(status int, body string) string {
	if status != http.StatusConflict || !strings.Contains(body, "已存在") {
		return ""
	}
	// 注意**不要断言「内容不同」**：服务端对同名文件默认拒绝（无论内容是否相同），真机实测
	// 相同内容重传同样 409。误导性的「不同内容」会让用户以为必须改内容，或去排查不存在的问题。
	return "（目标路径已存在同名文件，服务端默认拒绝覆盖；如内容相同无需重传，可加 --skip-existing 跳过；" +
		"否则请先删除/改名，或由服务端开启 versioning 以允许覆盖）"
}

// sameContentChecksum 判断「服务端已有文件的 checksum」与「本次待传内容」是否同一份内容。
// 状态未给 checksum（老服务端/无台账）⇒ 视为一致（保持既有幂等语义，不因缺字段退化）。
func sameContentChecksum(existing, want string) bool {
	if existing == "" || want == "" {
		return true
	}
	return strings.EqualFold(existing, want)
}

// tryResumeSession 尝试续传已有的上传会话。
// 返回专用结果类型 tryResumeResult。
//
// 解析复用导出的 UploadStatus（与服务端 pkg/files.ChunkStatusResponse 逐字对应），
// 本函数只保留「续传语义」的宽容处理：任何非 2xx / 无会话 / 解析失败一律视为
// 「无可用会话」⇒ shouldContinue，由调用方走新建会话路径。
func (c *FileClient) tryResumeSession(ctx context.Context, p resumeSessionParams) tryResumeResult {
	statusData, statusErr := c.UploadStatus(ctx, p.UploadID, p.Filename)
	if statusErr != nil || statusData == nil || !statusData.Success {
		return tryResumeResult{shouldContinue: true}
	}

	if statusData.Completed {
		// **必须核对内容**（2026-11-27 审查，P1）：服务端的 Completed 只表示
		// 「这个路径已有完整文件」（`checkFileExistsStatus` 按路径存在性回答，并带上**该文件**的
		// checksum），不表示「你要传的这份内容已经在上面」。此前无条件短路成功 ⇒
		// 「把 B 覆盖写到一个已有 A 的路径」被静默当成成功，实际内容仍是 A（返回 nil error、
		// 日志写「文件已存在」，上层以为已更新——sdserver 重传/纠错、sync 工具都受影响）。
		//
		// 判据：状态回报的 checksum 与本次待传一致（或状态没给 checksum）⇒ 幂等命中；
		// 不一致 ⇒ **不短路**，继续走新建会话，让服务端按自身策略覆盖（versioning 开）或
		// 明确 409（versioning 关）——绝不静默成功。
		if sameContentChecksum(statusData.FileChecksum, p.FileChecksum) {
			c.logger.InfoContext(ctx, "文件已存在且内容一致，直接返回成功", "file_name", p.Filename, "checksum", shortid.ShortHash(p.FileChecksum))
			return tryResumeResult{result: &ChunkedUploadResult{
				Success:      true,
				UploadID:     p.UploadID,
				Filename:     p.Filename,
				FileChecksum: p.FileChecksum,
				Message:      "文件已存在",
				Outcome:      UploadOutcomeUnchanged, // 客户端短路：未传任何分块
			}, shouldContinue: false}
		}
		c.logger.InfoContext(ctx, "目标路径已有不同内容的文件，继续上传（不短路）",
			"file_name", p.Filename, "existing", shortid.ShortHash(statusData.FileChecksum),
			"want", shortid.ShortHash(p.FileChecksum))
	}

	if statusData.UploadID != "" {
		// 续传命中：采用服务端返回的 session id（任务 12 起为裸 id，无 owner 前缀；
		// 租户隔离由服务端 per-tenant chunk 桶物理保证）。后续 chunk/complete 沿用该 id。
		serverID := statusData.UploadID
		c.logger.InfoContext(ctx, "续传会话已恢复", "upload_id", shortid.ShortHash(serverID),
			"missing", len(statusData.MissingChunks), "total", statusData.TotalChunks)
		result, err := c.uploadChunks(ctx, statusData.MissingChunks, chunkUploadOpts{
			filePath:     p.LocalPath,
			uploadID:     serverID,
			chunkSize:    p.ChunkSize,
			fileSize:     p.FileSize,
			totalChunks:  statusData.TotalChunks,
			fileChecksum: p.FileChecksum,
			filename:     p.Filename,
			concurrency:  p.Concurrency,
			modTime:      p.ModTime,
		})
		return tryResumeResult{result: result, serverUploadID: serverID, err: err, shouldContinue: false}
	}

	return tryResumeResult{shouldContinue: true}
}

// initNewUploadSession 创建新的上传 session，并返回（服务端 session 完整 id、服务端 chunk_size、总块数）。
// 服务端在多租户下会对会话 key 做 owner 前缀隔离，返回的 upload_id 可能带前缀，
// 后续 chunk/complete/status 必须沿用该完整 id（否则 404）。
func (c *FileClient) initNewUploadSession(ctx context.Context, p resumeSessionParams) (string, int64, int, error) {
	initBody := chunkedInitRequest{
		UploadID:     p.UploadID,
		Filename:     p.Filename,
		TotalSize:    p.FileSize,
		ChunkSize:    p.ChunkSize,
		TotalChunks:  p.TotalChunks,
		FileChecksum: p.FileChecksum,
		FileModTime:  p.ModTime.UnixNano(),
		Volume:       c.volume,
		MetaExtra:    p.MetaExtra,
	}
	initJSON, _ := json.Marshal(initBody)

	resp, err := c.doRequest(ctx, "POST", "/upload/init", bytes.NewReader(initJSON), http.Header{
		headerContentType: {"application/json"},
	})
	if err != nil {
		return "", 0, 0, fmt.Errorf("初始化上传失败: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		if resp.StatusCode == http.StatusConflict && strings.Contains(string(body), "已存在") {
			return "", 0, 0, fmt.Errorf("初始化上传失败 (HTTP %d): %s%s: %w", resp.StatusCode,
				string(body), conflictHint(resp.StatusCode, string(body)), ErrAlreadyExists)
		}
		return "", 0, 0, fmt.Errorf("初始化上传失败 (HTTP %d): %s%s", resp.StatusCode,
			string(body), conflictHint(resp.StatusCode, string(body)))
	}

	var initResult struct {
		Success   bool   `json:"success"`
		UploadID  string `json:"upload_id"`
		ChunkSize int64  `json:"chunk_size"`
		Message   string `json:"message"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&initResult); err != nil {
		return "", 0, 0, fmt.Errorf("解析 init 响应失败: %w", err)
	}
	if !initResult.Success {
		return "", 0, 0, fmt.Errorf("初始化上传失败: %s", initResult.Message)
	}

	// 如果 upload_id = "already_exists"，说明文件已存在且 checksum 匹配
	if initResult.UploadID == UploadIDAlreadyExists {
		return "", 0, -1, nil // -1 表示已存在
	}

	// 服务端可能返回带 owner 前缀的 session id（多租户隔离），后续请求必须沿用
	serverUploadID := initResult.UploadID
	if serverUploadID == "" {
		serverUploadID = p.UploadID
	}

	newChunkSize := p.ChunkSize
	if initResult.ChunkSize > 0 {
		newChunkSize = initResult.ChunkSize
	}
	newTotalChunks := int((p.FileSize + newChunkSize - 1) / newChunkSize)
	return serverUploadID, newChunkSize, newTotalChunks, nil
}

// ChunkedUpload 分块上传文件到指定的远端路径。支持续传。
//
// 参数：
//   - ctx: 上下文
//   - localPath: 本地文件路径
//   - remotePath: 远端路径（如 "dir1/file.txt"）
//   - opts: 可选参数
//
// 可选参数通过 ChunkedOption 函数设置：
//   - WithChunkedChunkSize(size): 分块大小
//   - WithChunkedConcurrency(n): 并发数
//   - WithChunkedResume(enabled): 续传模式
func (c *FileClient) ChunkedUpload(ctx context.Context, localPath, remotePath string, opts ...ChunkedOption) (*ChunkedUploadResult, error) {
	// 解析选项
	opt := &chunkedOpts{
		chunkSize:   c.chunkSize,
		concurrency: defaultConcurrency,
		resume:      true,
	}
	for _, o := range opts {
		o(opt)
	}
	maxChunk := c.maxChunkSize
	if maxChunk <= 0 {
		maxChunk = size.DefaultMaxChunkSize
	}

	file, err := os.Open(localPath)
	if err != nil {
		return nil, fmt.Errorf("打开文件失败: %w", err)
	}
	defer file.Close()

	stat, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("获取文件信息失败: %w", err)
	}
	fileSize := stat.Size()
	modTime := stat.ModTime()
	if opt.fileMTime > 0 {
		modTime = time.Unix(0, opt.fileMTime) // E2EE 加密上传：用源文件 mtime
	}

	if fileSize == 0 {
		// 0 字节文件没有可分块内容：回落普通上传（与下载 0 字节常规语义一致，
		// 避免 --chunked 在含 0 字节文件的批/递归上传中整批失败）。
		return c.chunkedUploadZero(ctx, localPath, remotePath, opt)
	}

	var fileChecksum string
	fileChecksum, _, err = c.calcFileChecksum(localPath, file, fileSize, modTime)
	if err != nil {
		return nil, err
	}

	// 自适应分块大小
	chunkSize := calcChunkSize(fileSize, opt.chunkSize, maxChunk)
	totalChunks := int((fileSize + chunkSize - 1) / chunkSize)
	filename := filepath.ToSlash(filepath.Clean(remotePath))
	uploadID := generateUploadID(filename, fileSize, modTime, fileChecksum)

	c.logger.InfoContext(ctx, "分块上传开始", "file_name", filename, "file_size", fileSize,
		"chunk_size", chunkSize, "total_chunks", totalChunks, "upload_id", shortid.ShortHash(uploadID))

	// 尝试续传
	if opt.resume {
		res := c.tryResumeSession(ctx, resumeSessionParams{
			UploadID:     uploadID,
			Filename:     filename,
			LocalPath:    localPath,
			FileChecksum: fileChecksum,
			FileSize:     fileSize,
			ChunkSize:    chunkSize,
			TotalChunks:  totalChunks,
			Concurrency:  opt.concurrency,
			MetaExtra:    opt.metaExtra,
		})
		// 续传命中时 tryResumeSession 内部已用服务端完整 session id 上传缺失分块并 complete，
		// 返回的 result 就是最终结果（续传路径无需再改 uploadID）。
		if !res.shouldContinue {
			return res.result, res.err
		}
	}

	// 新文件 / 不在上传中，创建新 session
	c.logger.InfoContext(ctx, "新上传", "file_name", filename, "upload_id", shortid.ShortHash(uploadID))

	serverUploadID, newChunkSize, newTotalChunks, err := c.initNewUploadSession(ctx, resumeSessionParams{
		UploadID:     uploadID,
		Filename:     filename,
		FileChecksum: fileChecksum,
		FileSize:     fileSize,
		ChunkSize:    chunkSize,
		MetaExtra:    opt.metaExtra,
		TotalChunks:  totalChunks,
		ModTime:      modTime,
	})
	if err != nil {
		return nil, err
	}
	if newTotalChunks == -1 {
		c.logger.InfoContext(ctx, "文件已存在，直接返回成功", "file_name", filename)
		return &ChunkedUploadResult{
			Success:      true,
			UploadID:     UploadIDAlreadyExists,
			Filename:     filename,
			FileChecksum: fileChecksum,
		}, nil
	}
	// 服务端在多租户下会返回带 owner 前缀的 session id，后续 chunk/complete/status
	// 必须沿用该完整 id（否则 404）。同时自适应采用服务端协商的 chunk_size。
	if serverUploadID != uploadID {
		c.logger.InfoContext(ctx, "服务端返回带 owner 前缀的 session id", "old", shortid.ShortHash(uploadID), "new", shortid.ShortHash(serverUploadID))
		uploadID = serverUploadID
	}
	if newChunkSize != chunkSize {
		chunkSize = newChunkSize
		totalChunks = newTotalChunks
		c.logger.InfoContext(ctx, "服务端返回的 chunk_size", "chunk_size", chunkSize, "total_chunks", totalChunks)
	}

	// 上传全部分块
	allChunks := make([]int, totalChunks)
	for i := 0; i < totalChunks; i++ {
		allChunks[i] = i
	}
	return c.uploadChunks(ctx, allChunks, chunkUploadOpts{
		filePath:     localPath,
		uploadID:     uploadID,
		chunkSize:    chunkSize,
		fileSize:     fileSize,
		totalChunks:  totalChunks,
		fileChecksum: fileChecksum,
		filename:     filename,
		concurrency:  opt.concurrency,
		modTime:      modTime,
	})
}

// chunkedUploadZero 把 0 字节分块上传回落到普通上传（复用 Upload 的断点重试/响应解析），
// 保留 ChunkedOption 中的 meta_extra 与 mtime 语义；返回与分块一致的结果形状（TotalChunks=0）。
func (c *FileClient) chunkedUploadZero(ctx context.Context, localPath, remotePath string, opt *chunkedOpts) (*ChunkedUploadResult, error) {
	upOpts := make([]UploadOption, 0, 2)
	if len(opt.metaExtra) > 0 {
		upOpts = append(upOpts, WithMetaExtra(opt.metaExtra))
	}
	if opt.fileMTime > 0 {
		upOpts = append(upOpts, WithFileMTime(opt.fileMTime))
	}
	res, err := c.Upload(ctx, localPath, remotePath, upOpts...)
	if err != nil {
		return nil, err
	}
	if res == nil {
		return nil, fmt.Errorf("上传失败: 服务端未返回结果")
	}
	filename := filepath.ToSlash(filepath.Clean(remotePath))
	c.logger.InfoContext(ctx, "0 字节分块上传回落普通上传", "file_name", filename)
	return &ChunkedUploadResult{
		Success:      res.Success,
		Filename:     filename,
		FileChecksum: res.Checksum,
		Message:      res.Message,
		Outcome:      res.Outcome,
	}, nil
}

// chunkUploadOpts 是 uploadChunks 的参数集合，用于减少函数参数数量（go:S107）。
type chunkUploadOpts struct {
	filePath     string
	uploadID     string
	chunkSize    int64
	fileSize     int64
	totalChunks  int
	fileChecksum string
	filename     string
	concurrency  int
	modTime      time.Time
}

// uploadChunks 上传指定索引列表的分块，然后完成上传。
func (c *FileClient) uploadChunks(ctx context.Context, chunkIndices []int, opts chunkUploadOpts) (*ChunkedUploadResult, error) {
	uploader := newChunkedUploader(chunkedUploaderOpts{
		client:      c,
		filePath:    opts.filePath,
		uploadID:    opts.uploadID,
		chunkSize:   opts.chunkSize,
		fileSize:    opts.fileSize,
		totalChunks: opts.totalChunks,
		checksum:    opts.fileChecksum,
		filename:    opts.filename,
		concurrency: opts.concurrency,
		modTime:     opts.modTime,
	})
	return uploader.run(ctx, chunkIndices)
}

// downloadParams 分块下载的参数。
type downloadParams struct {
	chunkSize   int64
	concurrency int
	maxChunk    int64
	kind        string
	resume      bool
}

// getDownloadParams 解析分块下载的选项参数。
func getDownloadParams(c *FileClient, opts ...ChunkedOption) *downloadParams {
	opt := &chunkedOpts{
		chunkSize:   c.chunkSize,
		concurrency: defaultDownloadConcurrency,
	}
	for _, o := range opts {
		o(opt)
	}
	maxChunk := c.maxChunkSize
	if maxChunk <= 0 {
		maxChunk = size.DefaultMaxChunkSize
	}
	return &downloadParams{
		chunkSize:   opt.chunkSize,
		concurrency: opt.concurrency,
		maxChunk:    maxChunk,
		kind:        opt.kind,
		resume:      opt.resume,
	}
}

// getFileStat 通过 HEAD 请求获取远端文件的元信息。
// kind 非空时追加 &kind=<kind>（如 cloud_archive），服务端据此解析归档目录。
func getFileStat(ctx context.Context, c *FileClient, filename, kind string) (fileSize int64, checksum string, modTime int64, err error) {
	statPath := "/api/files/stat?filename=" + url.QueryEscape(filename)
	if kind != "" {
		statPath += "&kind=" + url.QueryEscape(kind)
	} else {
		statPath += c.volumeQueryPart()
	}
	statResp, err := c.doRequest(ctx, "HEAD", statPath, nil, nil)
	if err != nil {
		return 0, "", 0, fmt.Errorf("无法获取文件信息: %s: %w", filename, err)
	}
	if statResp == nil {
		return 0, "", 0, fmt.Errorf("无法获取文件信息: %s", filename)
	}
	defer statResp.Body.Close()
	if statResp.StatusCode != http.StatusOK {
		if statResp.StatusCode == http.StatusNotFound {
			// 404 ⇒ ErrNotFound：调用方可据此补「远端是目录/路径写错」等可操作提示。
			return 0, "", 0, fmt.Errorf("无法获取文件信息: %s (HTTP %d): %w",
				filename, statResp.StatusCode, ErrNotFound)
		}
		return 0, "", 0, fmt.Errorf("无法获取文件信息: %s (HTTP %d)", filename, statResp.StatusCode)
	}
	// 200 响应里的 X-File-Size=0 是**合法的空文件**（常规文件系统语义），不得当错误；
	// 但缺头/非数字/负数仍按元信息不可用 fail-closed。
	sizeStr := strings.TrimSpace(statResp.Header.Get(httpx.HeaderFileSize))
	if sizeStr == "" {
		return 0, "", 0, fmt.Errorf("无法获取文件信息: %s（缺少 %s）", filename, httpx.HeaderFileSize)
	}
	fileSize, perr := strconv.ParseInt(sizeStr, 10, 64)
	if perr != nil || fileSize < 0 {
		return 0, "", 0, fmt.Errorf("无法获取文件信息: %s（非法 %s=%q）", filename, httpx.HeaderFileSize, sizeStr)
	}
	checksum = statResp.Header.Get(headerFileChecksum)
	if m := statResp.Header.Get(headerFileMTime); m != "" {
		modTime, _ = strconv.ParseInt(m, 10, 64)
	}
	return fileSize, checksum, modTime, nil
}
