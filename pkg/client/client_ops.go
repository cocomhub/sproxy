// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// client_ops.go 是 SDK 的**文件操作面**：Upload / Download（含 CloudArchive）/ Delete /
// Rename / Stat / List / ListWithPagination / Search / Mkdir / Rmdir / BatchDelete / BatchRename，
// 以及配套 DTO、checksum 计算与输出路径解析。
//
// 拆分说明见 client.go 顶部。

package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/internal/httpx"

	"github.com/cocomhub/sproxy/internal/shortid"
)

// calculateChecksum 计算文件的 SHA-256 十六进制摘要（无缓存版本）。
// 与 calcFileChecksum（带缓存，位于 chunked.go）不同，此函数每次调用都重新计算。
func calculateChecksum(filePath string) (string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Upload 上传本地文件到 sproxy 服务端的指定远端路径。
//
// localPath 为本地文件路径，remotePath 为远端路径（如 "dir1/file.txt"），保留目录结构。
// 如果启用了 checksum 校验（默认开启），会在上传前计算文件的 SHA-256，
// 并通过 X-File-Checksum 请求头发送给服务端进行完整性校验。
// 同时通过 X-File-MTime 请求头传递文件的修改时间。
// 如果配置了 tunnel_key，上传数据将通过加密隧道传输。
//
// 设计说明：X-File-Checksum 请求头必须在 doRequest 调用前设置，而 body 的 SHA-256
// 需要在 multipart 写入过程中流式计算。标准库的 net/http 在发送请求时先发 header 再发 body，
// 因此无法在 body 流式写入的同时获取 checksum 并设置 header。io.TeeReader 方案在此不适用。
// 对于 ≤ 100 MiB 的文件推荐使用本方法。超过 100 MiB 的大文件请使用 ChunkedUpload
// 分块上传以获得更好的性能与并发控制。Upload 不会自动委派到 ChunkedUpload。
func (c *FileClient) Upload(ctx context.Context, localPath, remotePath string, opts ...UploadOption) (*UploadResult, error) {
	return c.uploadWithOpts(ctx, localPath, remotePath, opts...)
}

// uploadWithOpts 是 Upload 的可选项实现。
func (c *FileClient) uploadWithOpts(ctx context.Context, localPath, remotePath string, opts ...UploadOption) (*UploadResult, error) {
	uo := uploadOptions{}
	for _, o := range opts {
		if o != nil {
			o(&uo)
		}
	}
	if remotePath == "" {
		return nil, fmt.Errorf("remotePath 不能为空")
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

	var fileChecksum string
	h := sha256.New()
	if _, err = io.Copy(h, file); err != nil {
		return nil, fmt.Errorf("计算 SHA-256 失败: %w", err)
	}
	fileChecksum = hex.EncodeToString(h.Sum(nil))
	c.logger.DebugContext(ctx, "文件 SHA-256", "file_path", localPath, "remote_path", remotePath, "checksum", shortid.ShortHash(fileChecksum))
	if _, err = file.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("重置文件指针失败: %w", err)
	}

	remoteClean := filepath.ToSlash(filepath.Clean(remotePath))
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)

	var uploadWg sync.WaitGroup
	uploadWg.Go(func() {
		defer pw.Close()
		defer mw.Close()
		streamUploadMultipart(ctx, pw, mw, uploadFileParams{file: file, remoteName: remoteClean, fileSize: fileSize, volume: c.volume, progressFn: c.progress()})
	})

	mtime := stat.ModTime().UnixNano()
	if uo.MTime > 0 {
		mtime = uo.MTime // E2EE 加密上传：用**源文件** mtime（临时密文文件的 mtime 是加密时刻）
	}
	headers := buildUploadHeaders(mw, fileChecksum, remoteClean, mtime, uo.MetaExtra)

	resp, err := c.doRequest(ctx, "POST", "/upload", pr, headers)
	uploadWg.Wait()
	if err != nil {
		pr.Close()
		return nil, fmt.Errorf(errFmtRequestFailed, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return c.handleUploadError(ctx, resp, uploadRetryCtx{
			localPath: localPath, remotePath: remotePath, pr: pr,
			metaExtra: uo.MetaExtra, mtime: mtime,
		})
	}

	var result UploadResult
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf(errFmtParseResponse, err)
	}
	if v := resp.Header.Get(headerVolume); v != "" {
		result.Volume = v
	}

	if !result.Success {
		return &result, fmt.Errorf("上传失败: %s", result.Message)
	}

	return &result, nil
}

// uploadFileParams 描述 multipart 的 file 数据段参数（打包为一组避免
// streamUploadMultipart 参数过多——S107）。
type uploadFileParams struct {
	file       *os.File
	remoteName string // multipart form 的 filename（已 filepath.ToSlash + Clean）
	fileSize   int64
	volume     string // 可选 volume 字段
	progressFn func(string, int64, int64)
}

// streamUploadMultipart 在 io.Pipe 写侧流式构建上传 multipart 体（volume 字段 + file 数据段）。
// 任一阶段 ctx 取消或写入失败即关闭 pw。
func streamUploadMultipart(ctx context.Context, pw *io.PipeWriter, mw *multipart.Writer, p uploadFileParams) {
	if pipeAbortIfDone(ctx, pw) {
		return
	}
	if p.volume != "" {
		if vErr := mw.WriteField("volume", p.volume); vErr != nil {
			pw.CloseWithError(fmt.Errorf("写入 volume 字段: %w", vErr))
			return
		}
	}
	part, wErr := mw.CreateFormFile("file", p.remoteName)
	if wErr != nil {
		pw.CloseWithError(wErr)
		return
	}
	var src io.Reader = p.file
	if p.progressFn != nil {
		p.progressFn("上传", 0, p.fileSize)
		src = NewProgressReader(p.file, p.fileSize, func(read, total int64) {
			p.progressFn("上传", read, total)
		})
	}
	if _, copyErr := io.Copy(part, src); copyErr != nil {
		pw.CloseWithError(copyErr)
		return
	}
}

// handleUploadError 处理普通上传的非 2xx 响应：自动转分块/507 映射/普通错误。
// 自动转分块成功路径返回 UploadResult（含新会话 checksum），其余返回错误。
// uploadRetryCtx 是「自动转分块重试」需要的上下文（打包避免参数过多触发 S107）。
type uploadRetryCtx struct {
	localPath  string
	remotePath string
	pr         *io.PipeReader
	metaExtra  map[string]any
	// mtime 是本次上传**要记录的**文件时间（E2EE 上传时是源文件 mtime）；
	// 自动转分块必须透传，否则 mtime 会退回密文临时文件的（#2267 的回归）。
	mtime int64
}

func (c *FileClient) handleUploadError(ctx context.Context, resp *http.Response, rc uploadRetryCtx) (*UploadResult, error) {
	localPath, remotePath, pr, metaExtra := rc.localPath, rc.remotePath, rc.pr, rc.metaExtra
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	// 服务端标记超限（X-Auto-Chunked: true）→ 自动转分块重试（roadmap 2.3 P0）：
	// 普通上传超 max_upload_bytes 时无需调用方感知，客户端自动切分块协议。
	if resp.StatusCode == http.StatusRequestEntityTooLarge && resp.Header.Get(headerAutoChunk) == "true" {
		pr.Close()
		// 元数据必须随分块 init 一起带过去：WithMetaExtra 只在单次上传走 header，
		// 自动转分块时若不透传，大文件的 meta 会静默丢失。
		chunkOpts := []ChunkedOption{WithChunkedMetaExtra(metaExtra)}
		if rc.mtime > 0 {
			// **mtime 必须透传**（否则自动转分块会把源 mtime 换成临时密文文件的 mtime）。
			chunkOpts = append(chunkOpts, WithChunkedMTime(rc.mtime))
		}
		cr, cerr := c.ChunkedUpload(ctx, localPath, remotePath, chunkOpts...)
		if cerr != nil {
			return nil, cerr
		}
		return &UploadResult{Success: cr.Success, Message: cr.Message, Checksum: cr.FileChecksum, Outcome: cr.Outcome}, nil
	}
	err := fmt.Errorf("上传失败 (HTTP %d): %s", resp.StatusCode, string(body))
	// 存储不足（HTTP 507）映射为 ErrStorageFull 哨兵错误，供调用方 errors.Is 精确判断
	// （与 doRequest 的 507 映射一致；上传是对 507 做业务响应的路径，需在此补映射）。
	if resp.StatusCode == http.StatusInsufficientStorage {
		return nil, fmt.Errorf("%w: %s", ErrStorageFull, err.Error())
	}
	// 目标已存在（同名文件；**内容相同也 409**）⇒ 哨兵供 `--skip-existing` 判断，
	// 并补与分块路径**同一份**的指路文案（conflictHint 是唯一实现）。
	if resp.StatusCode == http.StatusConflict && strings.Contains(string(body), "已存在") {
		// 哨兵放**后面**：用户可见文案仍以原错误开头（`already exists: …` 前置会让 CLI 输出错乱）。
		return nil, fmt.Errorf("%s%s: %w", err.Error(),
			conflictHint(resp.StatusCode, string(body)), ErrAlreadyExists)
	}
	return nil, err
}

// Mkdir 在服务端创建指定子目录。
func (c *FileClient) Mkdir(ctx context.Context, dirname string) error {
	if containsPathTraversal(dirname) {
		return fmt.Errorf("dirname 不能包含路径穿越符 '..'")
	}
	// 卷上下文（多卷）：漏带会导致服务端按 auto 解析 ⇒ `--volume`/卷 URI 静默失效
	// （表现：mkdir 落在本地卷、加密卷上看不到目录）。
	mkQuery := url.Values{}
	mkQuery.Set("dirname", dirname)
	c.appendVolumeQuery(mkQuery)
	urlPath := "/mkdir?" + mkQuery.Encode()
	resp, err := c.doRequest(ctx, "POST", urlPath, nil, nil)
	if err != nil {
		return fmt.Errorf(errFmtRequestFailed, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		if resp.StatusCode == http.StatusInsufficientStorage {
			return fmt.Errorf("%w: %s", ErrStorageFull, fmt.Sprintf("创建目录失败 (HTTP %d): %s", resp.StatusCode, string(body)))
		}
		return fmt.Errorf("创建目录失败 (HTTP %d): %s", resp.StatusCode, string(body))
	}
	return nil
}

// Rmdir 在服务端删除指定目录（含所有内容）。
// Rmdir 删除目录（force=true 表示「已确认删除」，服务端据此放行递归删；false → 服务端 400）。
// 确认责任在调用方（CLI 的 --force 或非空目录的交互确认）——服务端 require force 是**最后一道**
// 闸门，客户端把「用户已确认」翻成 force=true。
func (c *FileClient) Rmdir(ctx context.Context, dirname string, force bool) error {
	if containsPathTraversal(dirname) {
		return fmt.Errorf("dirname 不能包含路径穿越符 '..'")
	}
	rmQuery := url.Values{}
	rmQuery.Set("dirname", dirname)
	if force {
		rmQuery.Set("force", "true")
	}
	c.appendVolumeQuery(rmQuery)
	urlPath := "/rmdir?" + rmQuery.Encode()
	resp, err := c.doRequest(ctx, "POST", urlPath, nil, nil)
	if err != nil {
		return fmt.Errorf(errFmtRequestFailed, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		if resp.StatusCode == http.StatusInsufficientStorage {
			return fmt.Errorf("%w: %s", ErrStorageFull, fmt.Sprintf("删除目录失败 (HTTP %d): %s", resp.StatusCode, string(body)))
		}
		return fmt.Errorf("删除目录失败 (HTTP %d): %s", resp.StatusCode, string(body))
	}
	return nil
}

// Download 从 sproxy 服务端下载文件并保存到本地。
//
// outputPath 指定本地保存路径；为空时使用 filename。
// 如果启用了 checksum 校验（默认开启），会在下载后验证服务端返回的 X-File-Checksum。
// 如果配置了 tunnel_key，下载数据将通过加密隧道传输。

// resolveOutputPath 解析输出路径：outputPath 为空时使用 filename 作为默认值，否则校验 outputPath。
func resolveOutputPath(filename, outputPath string) (string, error) {
	if outputPath == "" {
		outputPath = filename
		if containsPathTraversal(filepath.Clean(outputPath)) {
			return "", fmt.Errorf("文件名不能包含路径穿越符 '..'")
		}
		return outputPath, nil
	}
	if err := validateOutputPath(outputPath); err != nil {
		return "", err
	}
	return outputPath, nil
}

// validateOutputPath 校验输出路径，防止路径穿越。
func validateOutputPath(path string) error {
	cleaned := filepath.Clean(path)
	if cleaned == "." {
		return fmt.Errorf("输出路径不能为空")
	}
	if containsPathTraversal(cleaned) {
		return fmt.Errorf("输出路径不能包含路径穿越符 '..'")
	}
	return nil
}

// Download 从 sproxy 服务端下载文件并保存到本地。
func (c *FileClient) Download(ctx context.Context, filename, outputPath string) error {
	return c.downloadTo(ctx, filename, outputPath, "", false)
}

// DownloadResumable 与 Download 相同，但启用断点续传：失败保留已收内容与 sidecar，
// 重入时用 `Range` 从断点继续；单次调用内也会自动退避重试（弱网自愈）。
func (c *FileClient) DownloadResumable(ctx context.Context, filename, outputPath string) error {
	return c.downloadTo(ctx, filename, outputPath, "", true)
}

// DownloadResumableNoAutoChunk 与 DownloadResumable 相同，但即使远端文件超过自动分块阈值
// 也不切换 ChunkedDownload，始终走单流 `/download`（供显式 `--chunked=false` 使用）。
func (c *FileClient) DownloadResumableNoAutoChunk(ctx context.Context, filename, outputPath string) error {
	return c.downloadToMode(ctx, filename, outputPath, "", true, false)
}

// DownloadCloudArchive 下载云任务归档文件（kind=cloud_archive）。
// name 为归档名（单文件名，如 "x.tar.gz"），服务端按 owner 在租户 archive 桶内拼接。
func (c *FileClient) DownloadCloudArchive(ctx context.Context, name, outputPath string) error {
	return c.downloadTo(ctx, name, outputPath, DownloadKindCloudArchive, false)
}

// remoteFileMeta 是下载前的远端文件身份（Stat 结果；Ok=false 表示 Stat 失败）。
type remoteFileMeta struct {
	Size     int64
	Checksum string
	MTime    int64
	Ok       bool
}

// downloadTo 是 Download / DownloadResumable / DownloadCloudArchive 的公共实现。
// downloadTo 是 Download / DownloadResumable / DownloadCloudArchive 的公共实现：执行一次
// downloadOnce；若判定「远端文件已变化（续传断点不可用）」，丢弃断点从零**重下一次**
// （只一次，避免死循环）。
func (c *FileClient) downloadTo(ctx context.Context, filename, outputPath, kind string, resume bool) error {
	return c.downloadToMode(ctx, filename, outputPath, kind, resume, true)
}

// downloadToMode 是 downloadTo 的内部实现；allowAutoChunk=false 时禁止大文件自动分块。
func (c *FileClient) downloadToMode(ctx context.Context, filename, outputPath, kind string, resume, allowAutoChunk bool) error {
	err := c.downloadOnce(ctx, filename, outputPath, kind, resume, allowAutoChunk)
	if errors.Is(err, errRemoteFileChanged) {
		// 用户要求（2026-11-07）：文件变化则从零下载，绝不把不同文件的字节拼到一个输出里。
		c.logger.WarnContext(ctx, "远端文件已变化：丢弃断点，从零重新下载",
			"file_name", outputPath, "error", err.Error())
		return c.downloadOnce(ctx, filename, outputPath, kind, resume, allowAutoChunk)
	}
	return err
}

// downloadOnce 是单次下载执行：预取远端身份，大文件走分块下载，否则单流（续传）下载。
// 大文件（超过自动分块阈值）优先走分块下载（断点续传/并发/逐块校验语义），
// 普通小文件走全量 /download（resume=true 时走 Range 单流续传）。
func (c *FileClient) downloadOnce(ctx context.Context, filename, outputPath, kind string, resume, allowAutoChunk bool) error {
	if containsPathTraversal(filename) {
		return fmt.Errorf("filename 不能包含路径穿越符 '..'")
	}
	outputPath, err := resolveOutputPath(filename, outputPath)
	if err != nil {
		return err
	}
	// 预取文件大小，超出自动分块阈值走 ChunkedDownload（kind/resume 同步透传）。
	fileSize, checksum, mtime, statErr := getFileStat(ctx, c, filename, kind)
	rm := remoteFileMeta{Size: fileSize, Checksum: checksum, MTime: mtime, Ok: statErr == nil}
	if shouldAutoChunkDownload(allowAutoChunk, statErr == nil, fileSize) {
		opts := []ChunkedOption{WithChunkedKind(kind)}
		if resume {
			opts = append(opts, WithChunkedResume(true))
		}
		return c.ChunkedDownload(ctx, filename, outputPath, opts...)
	}
	if resume && rm.Ok {
		return c.resumableStreamDownload(ctx, filename, outputPath, kind, rm)
	}
	return c.singleStreamDownload(ctx, filename, outputPath, kind)
}

// shouldAutoChunkDownload 判断是否允许按远端大小自动切换到 ChunkedDownload。
func shouldAutoChunkDownload(allow, statOK bool, size int64) bool {
	return allow && statOK && size > 0 && ShouldAutoChunk(size)
}

// downloadURLPath 拼装单流下载请求路径（含 kind/volume 参数）。
func (c *FileClient) downloadURLPath(filename, kind string) string {
	query := url.Values{"filename": {filename}}
	if kind != "" {
		query.Set("kind", kind)
	} else {
		c.appendVolumeQuery(query)
	}
	return "/download?" + query.Encode()
}

// singleStreamDownload 执行单次全量下载（无续传），失败即删不完整文件。
func (c *FileClient) singleStreamDownload(ctx context.Context, filename, outputPath, kind string) error {
	// **长下载跳过客户端级超时**（WithNoClientTimeout）：弱网大文件整请求可能远超
	// 默认 300s，否则 io.Copy 中途收到超时错误（隧道面 decrypt stream: unexpected EOF）。
	resp, err := c.doRequest(WithNoClientTimeout(ctx), "GET", c.downloadURLPath(filename, kind), nil, make(http.Header))
	if err != nil {
		return fmt.Errorf(errFmtRequestFailed, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		// 与 streamOnce 用同一类型：4xx 可判致命（isFatalDownloadError）+ 404 ⇒ ErrNotFound。
		return &downloadStatusError{code: resp.StatusCode, msg: string(body)}
	}
	serverCS := resp.Header.Get(headerFileChecksum)
	// **原子提交（2026-12-03，与分块下载同口径）**：先写 `<output>.part`，校验通过才
	// rename 为最终名。否则覆盖下载失败会**先毁掉旧文件**、再把半成品留在最终路径上。
	partialPath := outputPath + downloadPartialSuffix
	if err := c.writeBodyToOutput(partialPath, resp.Body, resp.ContentLength, serverCS); err != nil {
		os.Remove(partialPath)
		return err
	}
	if rerr := os.Rename(partialPath, outputPath); rerr != nil {
		os.Remove(partialPath)
		return fmt.Errorf("原子提交输出文件失败: %w", rerr)
	}
	c.restoreFileMTimeAfterDownload(outputPath, resp)
	return nil
}

// resumableStreamDownload 是单流断点续传下载：优先从既有 sidecar 断点续传，否则从头
// 开始；中断时保留已收内容 + sidecar（下次调用可继续），并在本次调用内按退避自动重试。
func (c *FileClient) resumableStreamDownload(ctx context.Context, filename, outputPath, kind string, rm remoteFileMeta) error {
	// **原子提交（2026-12-03）**：续传的工作文件与 sidecar 都绑 `<output>.part`，
	// 校验通过才 rename 为最终名（覆盖下载失败不会毁掉旧文件）。
	partialPath := outputPath + downloadPartialSuffix
	rs := c.loadStreamResume(filename, kind, partialPath, rm)
	rs, done := c.verifyOrResetIfComplete(ctx, filename, kind, partialPath, rm, rs)
	if done {
		return c.commitStreamOutput(partialPath, outputPath)
	}
	var lastErr error
	for attempt := range downloadStreamMaxAttempts {
		if attempt > 0 && !chunkDownloadSleep(ctx, streamRetryDelay(attempt)) {
			break
		}
		err := c.streamOnce(ctx, filename, partialPath, kind, rm, rs)
		if err == nil {
			if verr := c.verifyStreamedDownload(partialPath, rm); verr != nil {
				// 校验不过 = 收到的不是「同一文件的完整内容」（换文件/错位/损坏）⇒
				// 丢弃断点，交给 downloadTo 从零重下一次（绝不当作续传成功）。
				os.Remove(partialPath)
				removeDownloadResumeState(partialPath)
				return fmt.Errorf("%w: %w", errRemoteFileChanged, verr)
			}
			c.restoreResumeMTime(partialPath, rm)
			rs.finish()
			return c.commitStreamOutput(partialPath, outputPath)
		}
		lastErr = err
		if ctx.Err() != nil || isFatalDownloadError(err) {
			break
		}
		rs.save()
		c.logger.WarnContext(ctx, "下载中断，准备续传重试", "file_name", partialPath,
			"attempt", attempt+1, "offset", rs.offset(), "error", err.Error())
	}
	// 保留已收内容 + sidecar，便于下一次调用（或用户重跑）继续。
	// 续传恒开启（无 --resume flag）⇒ 再次执行同一命令即自动从断点续传（身份不一致则从零）。
	rs.save()
	return fmt.Errorf("下载失败（已保留断点；再次执行同一命令会自动续传）: %w", lastErr)
}

// verifyOrResetIfComplete 处理「文件已收满」快路径（强杀在收尾/落盘前）：直接按大小+
// checksum 校验；成功即完成（省去重下尾部），失败说明尾部未落盘/损坏 ⇒ 删文件+sidecar
// 并返回新跟踪器（调用方从头重下，fail-closed）。返回 (跟踪器, 是否已完成)。
func (c *FileClient) verifyOrResetIfComplete(ctx context.Context, filename, kind, outputPath string, rm remoteFileMeta, rs *downloadResume) (*downloadResume, bool) {
	fi, serr := os.Stat(outputPath)
	if serr != nil || fi.Size() != rm.Size {
		return rs, false
	}
	if verr := c.verifyStreamedDownload(outputPath, rm); verr == nil {
		c.restoreResumeMTime(outputPath, rm)
		rs.finish()
		return rs, true
	}
	c.logger.WarnContext(ctx, "已收满但校验失败，改为从头重下", "file_name", outputPath)
	os.Remove(outputPath)
	removeDownloadResumeState(outputPath)
	return newDownloadResume(outputPath, downloadResumeState{
		Filename: filename, Kind: kind, Size: rm.Size, Checksum: rm.Checksum, MTime: rm.MTime,
	}), false
}

// commitStreamOutput 把已校验的工作文件原子提交为最终名（同目录 rename，跨平台原子替换）。
//
// 为什么必须：单流（含续传）此前直接写最终路径 ⇒ 覆盖下载失败会**先毁旧文件**、再把
// 半成品留在最终名上；与分块下载（#1539 已改 `.part` + rename）语义不一致。
func (c *FileClient) commitStreamOutput(partialPath, outputPath string) error {
	if rerr := os.Rename(partialPath, outputPath); rerr != nil {
		os.Remove(partialPath)
		return fmt.Errorf("原子提交输出文件失败: %w", rerr)
	}
	return nil
}

// streamOnce 执行一次单流下载（可从 rs 的断点起）。返回 nil 表示本次读完响应体。
func (c *FileClient) streamOnce(ctx context.Context, filename, outputPath, kind string, rm remoteFileMeta, rs *downloadResume) error {
	offset := rs.offset()
	headers := make(http.Header)
	if h := downloadRangeHeader(offset); h != "" {
		headers.Set("Range", h)
		// **If-Range 强校验**：带上断点所属文件的校验器（ETag/Last-Modified）。服务端若
		// 发现文件已换 ⇒ 回 200 全量（而非返回新文件的错位区间）⇒ 下方按 200 重置
		// 到零重写，绝不拼接不同文件的字节（用户要求，2026-11-07）。
		if v := httpValidator(rm.Checksum, rm.MTime); v != "" {
			headers.Set("If-Range", v)
		}
	}
	resp, err := c.doRequest(WithNoClientTimeout(ctx), "GET", c.downloadURLPath(filename, kind), nil, headers)
	if err != nil {
		return fmt.Errorf(errFmtRequestFailed, err)
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
		if offset > 0 {
			// 服务端未处理 Range（或不支持）⇒ 返回全量：重置进度，由
			// copyStreamToFile（offset=0 时 O_TRUNC）截断重写，避免拼接错位。
			rs.resetOffset()
			offset = 0
		}
	case http.StatusPartialContent:
		if !contentRangeStartsAt(resp.Header.Get("Content-Range"), offset) {
			return fmt.Errorf("服务端 Range 响应异常: %q（期望从 %d 起）", resp.Header.Get("Content-Range"), offset)
		}
	default:
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return &downloadStatusError{code: resp.StatusCode, msg: string(body)}
	}
	return c.copyStreamToFile(outputPath, resp.Body, offset, rm.Size, rs)
}

// copyStreamToFile 把响应体写入输出文件（offset 处续写），并按已写字节推进续传进度。
func (c *FileClient) copyStreamToFile(outputPath string, body io.Reader, offset, total int64, rs *downloadResume) error {
	if ensureErr := ensureParentDir(outputPath); ensureErr != nil {
		return fmt.Errorf("创建输出目录失败: %w", ensureErr)
	}
	// offset=0（首次/全量重来）时 O_TRUNC：确保不残留旧文件尾部字节。
	flags := os.O_WRONLY | os.O_CREATE
	if offset == 0 {
		flags |= os.O_TRUNC
	}
	out, err := os.OpenFile(outputPath, flags, 0o644)
	if err != nil {
		return fmt.Errorf("创建文件失败: %w", err)
	}
	defer out.Close()
	if _, err := out.Seek(offset, io.SeekStart); err != nil {
		return fmt.Errorf("定位续传偏移失败: %w", err)
	}
	return c.copyStreamWithCheckpoint(out, body, offset, total, rs)
}

// copyStreamWithCheckpoint 逐块读写并推进续传进度（Gocognit：从 copyStreamToFile 抽出）。
//
// **逐块而非 io.Copy**：io.Copy 只有整体返回（成功或出错）才能拿到已写字节数 ⇒ 进程被
// 强杀/断电时 offset 恒为上次盘点值，重入只能从 0 重下，强行中断彻底失去续传意义。每次
// 写入后调 addOffset（内部按 1s/N 次节流落盘）。
func (c *FileClient) copyStreamWithCheckpoint(out *os.File, body io.Reader, offset, total int64, rs *downloadResume) error {
	buf := make([]byte, 64<<10)
	var written int64
	for {
		n, rerr := body.Read(buf)
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				return fmt.Errorf("写入文件失败: %w", werr)
			}
			written += int64(n)
			rs.addOffset(int64(n))
			if fn := c.progress(); fn != nil {
				fn("下载", offset+written, total)
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				return nil
			}
			return fmt.Errorf("写入文件失败: %w", rerr)
		}
	}
}

// loadStreamResume 读取并校验既有续传 sidecar；不匹配/缺失则删除陈旧 sidecar 并新建。
// **不删除输出文件**：无有效断点时由 copyStreamToFile（offset=0 的 O_TRUNC）在首次
// 写入时截断覆盖，避免「请求尚未发出就删掉既有完整文件」（如 404 时不应丢旧文件）。
//
// 断点有效性：`0 <= checkpoint <= 文件大小 <= 远端大小`。**允许 checkpoint 小于文件
// 大小**（进程被强杀时，已写入字节往往多于最后一次盘点值）——否则每次都因「侧车落后」
// 而被判陈旧重下（E2E 实测：offset=13.6MB / 文件=14.2MB ⇒ 从头重下）。续传从 checkpoint
// 开始，checkpoint 之后的尾部字节被重新覆盖（≤1s 数据）。
func (c *FileClient) loadStreamResume(filename, kind, outputPath string, rm remoteFileMeta) *downloadResume {
	if st, ok := loadDownloadResumeState(outputPath); ok &&
		st.downloadResumeMatches(filename, kind, rm.Size, rm.Checksum, rm.MTime, 0) {
		if fi, serr := os.Stat(outputPath); serr == nil && st.Offset >= 0 && st.Offset <= fi.Size() && fi.Size() <= rm.Size {
			c.logger.Info("下载续传：从断点继续", "file_name", outputPath, "offset", st.Offset, "local_size", fi.Size())
			return newDownloadResume(outputPath, *st)
		}
	}
	// 陈旧 sidecar：清掉，重新建立（输出文件在首次写入时截断覆盖）。
	removeDownloadResumeState(outputPath)
	return newDownloadResume(outputPath, downloadResumeState{
		Filename: filename, Kind: kind, Size: rm.Size, Checksum: rm.Checksum, MTime: rm.MTime,
	})
}

// verifyStreamedDownload 校验单流（续传）下载结果：有远端 checksum 则比对，否则大小 + 零窗兑底。
func (c *FileClient) verifyStreamedDownload(outputPath string, rm remoteFileMeta) error {
	if rm.Checksum != "" {
		return c.verifyChecksumAfterDownload(outputPath, rm.Checksum)
	}
	return verifySingleStreamOutput(outputPath, rm.Size)
}

// restoreResumeMTime 用 Stat 得到的远端修改时间恢复本地时间戳（单流续传路径）。
func (c *FileClient) restoreResumeMTime(outputPath string, rm remoteFileMeta) {
	if rm.MTime <= 0 {
		return
	}
	modTime := time.Unix(0, rm.MTime)
	if err := os.Chtimes(outputPath, modTime, modTime); err != nil {
		c.logger.Warn("设置文件时间戳失败", "file_name", outputPath, "error", err)
	}
}

// downloadStatusError 是下载响应的非 2xx 状态错误（区分可重试与致命：4xx 致命）。
type downloadStatusError struct {
	code int
	msg  string
}

func (e *downloadStatusError) Error() string {
	return fmt.Sprintf("下载失败 (状态码: %d): %s", e.code, e.msg)
}

// Unwrap 把 404 映射到 ErrNotFound（供调用方 errors.Is 判断并给出可操作提示，
// 例如「远端是目录，请用 -r」）。
func (e *downloadStatusError) Unwrap() error {
	if e.code == http.StatusNotFound {
		return ErrNotFound
	}
	return nil
}

// isFatalDownloadError 报告是否不应重试（4xx 客户端错误）。
func isFatalDownloadError(err error) bool {
	if se, ok := errors.AsType[*downloadStatusError](err); ok {
		return se.code >= 400 && se.code < 500
	}
	return false
}

// contentRangeStartsAt 解析 `Content-Range: bytes start-end/total` 并判断 start 是否为 want。
func contentRangeStartsAt(header string, want int64) bool {
	raw, ok := strings.CutPrefix(strings.TrimSpace(header), "bytes ")
	if !ok {
		return false
	}
	startS, _, ok := strings.Cut(raw, "-")
	if !ok {
		return false
	}
	start, err := strconv.ParseInt(strings.TrimSpace(startS), 10, 64)
	return err == nil && start == want
}

// streamRetryDelay 返回单流续传第 attempt 次重试前的退避（1s/2s/4s…封顶 30s）。
func streamRetryDelay(attempt int) time.Duration {
	d := min(time.Second<<uint(attempt-1), 30*time.Second)
	return d
}

// verifySingleStreamOutput 是单流下载的完整性兑底（无服务端 checksum 时）：大小一致 +
// 无大段零填充（2026-10-23：外部卷整流中途断流/错位会静默产出零填充文件）。
func verifySingleStreamOutput(outputPath string, size int64) error {
	if err := verifyOutputSize(outputPath, size); err != nil {
		return err
	}
	return verifyNoHugeZeroRuns(outputPath, size)
}

// writeBodyToOutput 把响应体写入输出文件并按完整性策略校验（2026-10-23 抽离，降 gocognit）：
// 有服务端 checksum → SHA-256 比对；无（外部卷整流）→ 大小 + 大段零窗兑底。
func (c *FileClient) writeBodyToOutput(outputPath string, body io.Reader, size int64, serverCS string) error {
	if ensureErr := ensureParentDir(outputPath); ensureErr != nil {
		return fmt.Errorf("创建输出目录失败: %w", ensureErr)
	}
	out, err := os.Create(outputPath)
	if err != nil {
		return fmt.Errorf("创建文件失败: %w", err)
	}
	defer out.Close()
	src := io.Reader(body)
	if fn := c.progress(); fn != nil {
		fn("下载", 0, size)
		src = NewProgressReader(body, size, func(read, total int64) {
			fn("下载", read, total)
		})
	}
	if _, err := io.Copy(out, src); err != nil {
		return fmt.Errorf("写入文件失败: %w", err)
	}
	if serverCS != "" {
		return c.verifyChecksumAfterDownload(outputPath, serverCS)
	}
	return verifySingleStreamOutput(outputPath, size)
}

// verifyChecksumAfterDownload 验证下载文件的 SHA-256 与服务端返回的一致。
func (c *FileClient) verifyChecksumAfterDownload(outputPath, serverCS string) error {
	c.logger.Debug("下载文件校验", "file_name", outputPath, "checksum", serverCS)
	localCS, err := calculateChecksum(outputPath)
	if err != nil {
		return fmt.Errorf("计算本地 SHA-256 失败: %w", err)
	}
	if serverCS != localCS {
		return fmt.Errorf("文件校验失败: 服务端 %s, 本地 %s", serverCS, localCS)
	}
	c.logger.Debug("文件校验通过", "checksum", serverCS)
	return nil
}

// restoreFileMTimeAfterDownload 从响应头恢复下载文件的修改时间。
func (c *FileClient) restoreFileMTimeAfterDownload(outputPath string, resp *http.Response) {
	if mtimeStr := resp.Header.Get(headerFileMTime); mtimeStr != "" {
		var mtimeInt int64
		if _, err := fmt.Sscanf(mtimeStr, "%d", &mtimeInt); err == nil && mtimeInt > 0 {
			modTime := time.Unix(0, mtimeInt)
			if err := os.Chtimes(outputPath, modTime, modTime); err != nil {
				c.logger.Warn("设置文件时间戳失败", "file_name", outputPath, "error", err)
			}
		}
	}
}

// Delete 从 sproxy 服务端删除文件。
//
// 默认通过 Stat 获取远端文件的 SHA-256 进行身份验证，无需本地文件。
// 如果提供了 localPath（非空），则会计算本地文件的 SHA-256 并与远端比对，一致才执行删除。
// 如果配置了 tunnel_key，删除请求将通过加密隧道传输。
func (c *FileClient) Delete(ctx context.Context, filename string, localPath string) error {
	if containsPathTraversal(filename) {
		return fmt.Errorf("文件名不能包含路径穿越符 '..'")
	}
	delQuery := url.Values{"filename": {filename}}
	c.appendVolumeQuery(delQuery)
	urlPath := "/delete?" + delQuery.Encode()
	headers := make(http.Header)

	// 先通过 Stat 获取远端 checksum
	fileChecksum, err := c.resolveDeleteChecksum(ctx, filename)
	if err != nil {
		return err
	}
	// 如果指定了本地文件路径，额外校验本地文件 checksum 与远端一致
	if cerr := verifyLocalChecksum(c, localPath, fileChecksum); cerr != nil {
		return cerr
	}

	headers.Set(headerFileChecksum, fileChecksum)

	resp, err := c.doRequest(ctx, "POST", urlPath, nil, headers)
	if err != nil {
		return fmt.Errorf(errFmtRequestFailed, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return deleteStatusError(resp)
	}

	var result UploadResult
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return fmt.Errorf(errFmtParseResponse, err)
	}

	if !result.Success {
		return fmt.Errorf("删除失败: %s", result.Message)
	}

	return nil
}

// resolveDeleteChecksum 通过 Stat 获取远端文件 checksum（删除前身份校验）。
func (c *FileClient) resolveDeleteChecksum(ctx context.Context, filename string) (string, error) {
	info, statErr := c.Stat(ctx, filename)
	if statErr == nil && info.Checksum != "" {
		return info.Checksum, nil
	}
	if statErr != nil {
		if errors.Is(statErr, ErrNotFound) {
			return "", &NotFoundError{Name: filename}
		}
		return "", fmt.Errorf("获取文件信息失败: %w", statErr)
	}
	return "", fmt.Errorf("远端文件 checksum 为空，无法删除: %s", filename)
}

// verifyLocalChecksum 若指定本地路径，校验本地 SHA-256 与远端一致（一致才删除）。
func verifyLocalChecksum(c *FileClient, localPath, fileChecksum string) error {
	if localPath == "" {
		return nil
	}
	localCS, err := calculateChecksum(localPath)
	if err != nil {
		return fmt.Errorf("计算本地文件 SHA-256 失败: %w", err)
	}
	if localCS != fileChecksum {
		return fmt.Errorf("本地文件 SHA-256 与远端不匹配，拒绝删除（远端: %s, 本地: %s）",
			shortid.ShortHash(fileChecksum), shortid.ShortHash(localCS))
	}
	c.logger.Debug("本地文件校验通过", "local_path", localPath, "checksum", shortid.ShortHash(fileChecksum))
	return nil
}

// deleteStatusError 把删除请求的非 2xx 响应映射为错误（507 映射为 ErrStorageFull）。
func deleteStatusError(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode == http.StatusInsufficientStorage {
		return fmt.Errorf("%w: %s", ErrStorageFull, fmt.Sprintf("删除失败 (HTTP %d): %s", resp.StatusCode, string(body)))
	}
	return fmt.Errorf("删除失败 (HTTP %d): %s", resp.StatusCode, string(body))
}

// FileInfo 表示远端单个文件的元信息（与服务端 listFiles 响应对齐）。
type FileInfo struct {
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	Checksum string `json:"checksum"`
	ModTime  int64  `json:"mod_time"` // UnixNano
	IsDir    bool   `json:"is_dir"`
	// Volume 是条目所在卷名（多卷聚合列表新增字段；旧服务端/单卷无卷语义时为空，向后兼容）。
	Volume string `json:"volume"`
}

// Rename 通过 POST /rename?from=&to= 在服务端将文件从 from 移到 to。
// 与 Delete 对称，必须传入 from 的当前 SHA-256 用于校验（避免误覆盖）。
//
// fromChecksum 通常通过先调用 Stat 获取；为空时方法报错。
func (c *FileClient) Rename(ctx context.Context, from, to, fromChecksum string) error {
	return c.RenameForce(ctx, from, to, fromChecksum, false)
}

// RenameForce 同 Rename，force=true 时显式允许**覆盖已存在的目标**（`mv -f` 语义）。
//
// 服务端在 force 下会先清理目标 rel 上属于旧文件的标签与版本目录（避免被新文件"继承"），
// 再按 POSIX 替换语义完成改名。默认 false ⇒ 目标存在 409（绝不静默覆盖）。
func (c *FileClient) RenameForce(ctx context.Context, from, to, fromChecksum string, force bool) error {
	if from == "" || to == "" {
		return fmt.Errorf("from / to 不能为空")
	}
	if containsPathTraversal(from) {
		return fmt.Errorf("源文件名不能包含路径穿越符 '..'")
	}
	if containsPathTraversal(to) {
		return fmt.Errorf("目标文件名不能包含路径穿越符 '..'")
	}
	if fromChecksum == "" {
		return fmt.Errorf("fromChecksum 不能为空（必须传入源文件 SHA-256 以防误覆盖）")
	}

	renameQuery := url.Values{"from": {from}, "to": {to}}
	if force {
		renameQuery.Set("force", "true")
	}
	c.appendVolumeQuery(renameQuery)
	urlPath := "/rename?" + renameQuery.Encode()
	headers := make(http.Header)
	headers.Set(headerFileChecksum, fromChecksum)

	resp, err := c.doRequest(ctx, "POST", urlPath, nil, headers)
	if err != nil {
		return fmt.Errorf(errFmtRequestFailed, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		if resp.StatusCode == http.StatusInsufficientStorage {
			return fmt.Errorf("%w: %s", ErrStorageFull, fmt.Sprintf("重命名失败 (HTTP %d): %s", resp.StatusCode, string(body)))
		}
		return fmt.Errorf("重命名失败 (HTTP %d): %s", resp.StatusCode, string(body))
	}
	return nil
}

// Tags 读单个文件的用户标签（`GET /api/tags?filename=`）。
func (c *FileClient) Tags(ctx context.Context, filename string) ([]string, error) {
	if filename == "" {
		return nil, fmt.Errorf("filename 不能为空")
	}
	q := url.Values{"filename": {filename}}
	c.appendVolumeQuery(q)
	var resp struct {
		Tags []string `json:"tags"`
	}
	if err := c.DoJSON(ctx, http.MethodGet, "/api/tags?"+q.Encode(), nil, &resp); err != nil {
		return nil, fmt.Errorf("读取标签失败: %w", err)
	}
	return resp.Tags, nil
}

// SetTags 覆盖写单个文件的标签（`POST /api/tags`，query 形态）；空列表 = 清空。
// SetProgress 设置进度回调（构造后注入；nil = 清除）。用于 CLI 显示上传/下载进度。
//
// 契约：回调可能在并发 goroutine 中调用（分块上传/下载），实现必须自己限频与串行化输出。
// **并发安全**：内部加锁（并发下载测试/CLI 多 goroutine 共用同一 client 都会设置）。
func (c *FileClient) SetProgress(fn func(label string, read, total int64)) {
	c.progressMu.Lock()
	c.progressFn = fn
	c.progressMu.Unlock()
}

// progress 读回当前进度回调（nil 安全；并发设置与读取安全）。
func (c *FileClient) progress() func(label string, read, total int64) {
	c.progressMu.RLock()
	defer c.progressMu.RUnlock()
	return c.progressFn
}

func (c *FileClient) SetTags(ctx context.Context, filename string, tags []string) error {
	if filename == "" {
		return fmt.Errorf("filename 不能为空")
	}
	q := url.Values{"filename": {filename}, "tags": {strings.Join(tags, ",")}}
	c.appendVolumeQuery(q)
	if err := c.DoJSON(ctx, http.MethodPost, "/api/tags?"+q.Encode(), nil, nil); err != nil {
		return fmt.Errorf("更新标签失败: %w", err)
	}
	return nil
}

// Stat 通过 HEAD /api/files/stat?filename=<name> 获取远端单个文件元信息。
// 响应来源于 X-File-Size、X-File-Checksum、X-File-MTime 三个响应头；不返回 body。
// 文件不存在时返回错误（HTTP 404 包装为 error）。
// volumeAuditGet 是**卷审计类只读端点**（meta-audit / orphans / 未来同类）的**唯一实现**。
//
// 收敛理由（2026-12-05）：`VolumeMetaAudit` 与 `VolumeOrphans` 此前是**两段 26 行的重复代码**
// （dupl 检出），只差 URL 后缀 / 响应上限 / 错误文案。这类端点会随运维能力增长继续增加
// ⇒ 收敛成一个实现，新增端点只需一行（`refresh` 也内联进来，不再另写一份）。
//
// 返回 (raw, statusCode, err)：
//   - 200 / 202 ⇒ 成功（202 = 后台任务进行中）；
//   - 501 ⇒ 该卷不支持该能力（**不得**当作"空结果"，调用方须按"不支持"处理）；
//   - 其它 ⇒ 错误（附响应体便于定位）。
func (c *FileClient) volumeAuditGet(ctx context.Context, volume, suffix, label string, refresh bool, maxBytes int64) ([]byte, int, error) {
	if volume == "" {
		return nil, 0, fmt.Errorf("volume 不能为空")
	}
	p := "/api/volumes/" + url.PathEscape(volume) + "/" + suffix
	if refresh {
		p += "?refresh=1"
	}
	resp, err := c.doRequest(ctx, "GET", p, nil, nil)
	if err != nil {
		return nil, 0, fmt.Errorf(errFmtRequestFailed, err)
	}
	defer resp.Body.Close()
	body, rerr := io.ReadAll(io.LimitReader(resp.Body, maxBytes))
	if rerr != nil {
		return nil, resp.StatusCode, fmt.Errorf("读取%s响应: %w", label, rerr)
	}
	switch resp.StatusCode {
	case http.StatusOK, http.StatusAccepted:
		return body, resp.StatusCode, nil
	case http.StatusNotImplemented:
		return nil, resp.StatusCode, nil
	default:
		return nil, resp.StatusCode, fmt.Errorf("%s失败 (HTTP %d): %s", label, resp.StatusCode, string(body))
	}
}

// VolumeMetaAudit 触发/查询卷的**元数据审计后台任务**（异步；202/200 语义同 VolumeOrphans）。
func (c *FileClient) VolumeMetaAudit(ctx context.Context, volume string, refresh bool) ([]byte, int, error) {
	return c.volumeAuditGet(ctx, volume, "meta-audit", "元数据审计", refresh, 32<<20)
}

// VolumeOrphans 触发/查询卷的**孤儿审计后台任务**（异步）。
//
// 返回 (raw, statusCode, err)：
//   - 202 ⇒ 任务进行中（`{"state":"running"}`）；
//   - 200 ⇒ 完成（`{"state":"done","report":{...}}`）；
//   - 501 ⇒ 该卷不支持审计（**不得**当作"无孤儿"✗）；
//   - 503 ⇒ 任务失败（可 `refresh=true` 重试）。
func (c *FileClient) VolumeOrphans(ctx context.Context, volume string, refresh bool) ([]byte, int, error) {
	return c.volumeAuditGet(ctx, volume, "orphans", "孤儿审计", refresh, 64<<20)
}

// LocateByChecksum 按**内容 sha256** 反查卷内路径（返回卷内 rel 列表；无命中 ⇒ 空）。
//
// 用途（2026-11-17）：上传结果/manifest 里的 rel 是**快照**，文件事后可能被改名纠正或目录搬移
// ⇒ 用旧 rel 做 Stat 会 not found。本方法让调用方按**内容**定位（同内容即同一文件）。
// 语义：服务端未装配该能力 ⇒ 返回 (nil, false)（调用方须按"不支持"处理，**不得**当作无命中 ✗）。
func (c *FileClient) LocateByChecksum(ctx context.Context, checksum string) ([]string, bool, error) {
	if checksum == "" {
		return nil, true, fmt.Errorf("checksum 不能为空")
	}
	q := url.Values{"checksum": {checksum}}
	c.appendVolumeQuery(q)
	resp, err := c.doRequest(ctx, "GET", "/api/files/locate?"+q.Encode(), nil, nil)
	if err != nil {
		return nil, true, fmt.Errorf(errFmtRequestFailed, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotImplemented {
		return nil, false, nil // 服务端未装配该能力（不是无命中）
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return nil, true, fmt.Errorf("按内容反查失败 (HTTP %d): %s", resp.StatusCode, string(body))
	}
	var out struct {
		Success bool     `json:"success"`
		Paths   []string `json:"paths"`
	}
	if derr := json.NewDecoder(resp.Body).Decode(&out); derr != nil {
		return nil, true, fmt.Errorf("解析按内容反查响应: %w", derr)
	}
	return out.Paths, true, nil
}

func (c *FileClient) Stat(ctx context.Context, filename string) (*FileInfo, error) {
	if filename == "" {
		return nil, fmt.Errorf("filename 不能为空")
	}
	if containsPathTraversal(filename) {
		return nil, fmt.Errorf("文件名不能包含路径穿越符 '..'")
	}
	statQuery := url.Values{"filename": {filename}}
	c.appendVolumeQuery(statQuery)
	urlPath := "/api/files/stat?" + statQuery.Encode()
	resp, err := c.doRequest(ctx, "HEAD", urlPath, nil, nil)
	if err != nil {
		return nil, fmt.Errorf(errFmtRequestFailed, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, filename)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("stat 失败 (HTTP %d)", resp.StatusCode)
	}

	info := &FileInfo{
		Name:     filename,
		Checksum: resp.Header.Get(headerFileChecksum),
		IsDir:    resp.Header.Get(httpx.HeaderFileIsDir) == "true",
	}
	if s := resp.Header.Get(httpx.HeaderFileSize); s != "" {
		_, _ = fmt.Sscanf(s, "%d", &info.Size)
	}
	if s := resp.Header.Get(headerFileMTime); s != "" {
		_, _ = fmt.Sscanf(s, "%d", &info.ModTime)
	}
	return info, nil
}

// buildSubdirPath 将子目录参数拼接为路径，并检查路径穿越。
// 返回 URL 编码后的路径字符串，可用于 URL query 参数。
func (c *FileClient) buildSubdirPath(subdirs []string) (string, error) {
	subdir := path.Join(append([]string{"/"}, subdirs...)...)
	if containsPathTraversal(subdir) {
		return "", fmt.Errorf("路径不能包含 '..'")
	}
	return url.QueryEscape(subdir), nil
}

// List 列出 sproxy 服务端上的文件，返回 name + size + checksum 的结构化列表。
//
// 支持可选的 offset 和 limit 分页参数。limit 为 0 表示不限制，offset 默认从 0 开始。
// 如果配置了 tunnel_key，列表请求将通过加密隧道传输。
func (c *FileClient) List(ctx context.Context, subdirs ...string) ([]FileInfo, error) {
	headers := make(http.Header)
	subdir, err := c.buildSubdirPath(subdirs)
	if err != nil {
		return nil, err
	}
	resp, err := c.doRequest(ctx, "GET", "/api/files?subdir="+subdir+c.volumeQueryPart(), nil, headers)
	if err != nil {
		return nil, fmt.Errorf(errFmtRequestFailed, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return nil, fmt.Errorf("列出文件失败 (HTTP %d): %s", resp.StatusCode, string(body))
	}

	var result SearchResult
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf(errFmtParseResponse, err)
	}

	return result.Files, nil
}

// SearchResult 是搜索的**完整结果**（含「不完整」标志）。
//
// 为什么必须暴露（2026-12-10）：只返回 `[]FileInfo` 会**丢掉** truncated/partial/failed_volumes
// ⇒ CLI/脚本无法区分「真的只有这些」与「被预算/超时截断了」（外部卷搜索默认单卷 3s 上限）。
type SearchResult struct {
	Files []FileInfo `json:"files"`
	// Total 是本次返回条数（服务端 total 字段）。
	Total int `json:"total"`
	// Partial 表示部分卷失败（failed_volumes 列出）。
	Partial bool `json:"partial,omitempty"`
	// FailedVolumes 是读取失败的卷名。
	FailedVolumes []string `json:"failed_volumes,omitempty"`
	// Truncated 表示结果**被预算/超时截断**（「没读完」≠「只有这些」）。
	Truncated bool `json:"truncated,omitempty"`
}

// SearchFull 与 SearchInVolumeTimeout 同参，但返回**完整结果**（含 truncated/partial）。
func (c *FileClient) SearchFull(ctx context.Context, q, volume string, timeout time.Duration) (SearchResult, error) {
	path := "/api/files/search?q=" + url.QueryEscape(q)
	if volume != "" {
		path += "&volume=" + url.QueryEscape(volume)
	}
	if timeout > 0 {
		path += "&timeout=" + url.QueryEscape(timeout.String())
	}
	headers := make(http.Header)
	resp, err := c.doRequest(ctx, "GET", path, nil, headers)
	if err != nil {
		return SearchResult{}, fmt.Errorf(errFmtRequestFailed, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return SearchResult{}, fmt.Errorf("搜索失败 (HTTP %d): %s", resp.StatusCode, string(body))
	}
	var result SearchResult
	if derr := json.NewDecoder(resp.Body).Decode(&result); derr != nil {
		return SearchResult{}, fmt.Errorf(errFmtParseResponse, derr)
	}
	return result, nil
}

// ListWithPagination 列出文件并返回分页信息。
// offset 从 0 开始，limit 为 0 表示不限制。
func (c *FileClient) ListWithPagination(ctx context.Context, offset, limit int, subdirs ...string) ([]FileInfo, int, error) {
	headers := make(http.Header)
	subdir, err := c.buildSubdirPath(subdirs)
	if err != nil {
		return nil, 0, err
	}
	urlPath := fmt.Sprintf("/api/files?subdir=%s&offset=%d&limit=%d", subdir, offset, limit) + c.volumeQueryPart()
	resp, err := c.doRequest(ctx, "GET", urlPath, nil, headers)
	if err != nil {
		return nil, 0, fmt.Errorf(errFmtRequestFailed, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return nil, 0, fmt.Errorf("列出文件失败 (HTTP %d): %s", resp.StatusCode, string(body))
	}

	var result struct {
		Files  []FileInfo `json:"files"`
		Total  int        `json:"total"`
		Offset int        `json:"offset"`
		Limit  int        `json:"limit"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, 0, fmt.Errorf(errFmtParseResponse, err)
	}

	return result.Files, result.Total, nil
}

// Search 搜索服务端文件名包含 q 的文件（不区分大小写）。
// 使用 GET /api/files/search?q=<keyword>，递归搜索全部目录。
func (c *FileClient) Search(ctx context.Context, q string) ([]FileInfo, error) {
	return c.SearchInVolume(ctx, q, "")
}

// SearchInVolume 在指定卷内搜索（volume 空 = 全部卷）。
func (c *FileClient) SearchInVolume(ctx context.Context, q, volume string) ([]FileInfo, error) {
	return c.SearchInVolumeTimeout(ctx, q, volume, 0)
}

// SearchInVolumeTimeout 在指定卷内搜索，timeout>0 时覆盖服务端单卷遍历默认上限（3s）。
func (c *FileClient) SearchInVolumeTimeout(ctx context.Context, q, volume string, timeout time.Duration) ([]FileInfo, error) {
	path := "/api/files/search?q=" + url.QueryEscape(q)
	if volume != "" {
		path += "&volume=" + url.QueryEscape(volume)
	}
	if timeout > 0 {
		path += "&timeout=" + url.QueryEscape(timeout.String())
	}
	headers := make(http.Header)
	resp, err := c.doRequest(ctx, "GET", path, nil, headers)
	if err != nil {
		return nil, fmt.Errorf(errFmtRequestFailed, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return nil, fmt.Errorf("搜索失败 (HTTP %d): %s", resp.StatusCode, string(body))
	}

	var result struct {
		Files []FileInfo `json:"files"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf(errFmtParseResponse, err)
	}

	return result.Files, nil
}

// BatchDeleteRequest 批量删除请求体
type BatchDeleteRequest struct {
	Files []BatchDeleteFile `json:"files"`
}

// BatchDeleteFile 单条删除文件
type BatchDeleteFile struct {
	Filename string `json:"filename"`
	Checksum string `json:"checksum"`
}

// BatchOperationResult 批量操作单条结果
type BatchOperationResult struct {
	Filename string `json:"filename"`
	Success  bool   `json:"success"`
	Message  string `json:"message"`
}

// BatchRenameRequest 批量重命名请求体
type BatchRenameRequest struct {
	Operations []BatchRenameOp `json:"operations"`
}

// BatchRenameOp 单条重命名操作
type BatchRenameOp struct {
	From     string `json:"from"`
	To       string `json:"to"`
	Checksum string `json:"checksum"`
}

// BatchDelete 批量删除文件。继续处理模式：单条失败不影响其余。
//
// checksum 缺失时经 Stat 逐条补齐（删除前身份校验，防 TOCTOU 误删；与单条 Delete
// 同契约）。补齐失败保持空值 ⇒ 服务端按「缺少 checksum」拒删（逐条失败，可观测）。
func (c *FileClient) BatchDelete(ctx context.Context, files []BatchDeleteFile) ([]BatchOperationResult, error) {
	if len(files) == 0 {
		return nil, fmt.Errorf("批量删除: 文件列表为空")
	}
	files = c.resolveBatchDeleteChecksums(ctx, files)
	req := BatchDeleteRequest{Files: files}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("序列化请求失败: %w", err)
	}
	resp, err := c.doRequest(ctx, "POST", "/api/batch/delete", bytes.NewReader(body), nil)
	if err != nil {
		return nil, fmt.Errorf(errFmtRequestFailed, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		if resp.StatusCode == http.StatusInsufficientStorage {
			return nil, fmt.Errorf("%w: %s", ErrStorageFull, fmt.Sprintf("批量删除失败 (HTTP %d): %s", resp.StatusCode, string(body)))
		}
		return nil, fmt.Errorf("批量删除失败 (HTTP %d): %s", resp.StatusCode, string(body))
	}
	var result struct {
		Results []BatchOperationResult `json:"results"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf(errFmtParseResponse, err)
	}
	return result.Results, nil
}

// resolveBatchDeleteChecksums 返回补齐 checksum 后的副本（不修改入参）：仅对空
// checksum 的条目经 Stat 取远端摘要；Stat 失败保持空（由服务端拒删并逐条回报）。
func (c *FileClient) resolveBatchDeleteChecksums(ctx context.Context, files []BatchDeleteFile) []BatchDeleteFile {
	out := make([]BatchDeleteFile, len(files))
	copy(out, files)
	for i := range out {
		if out[i].Checksum != "" {
			continue
		}
		if info, err := c.Stat(ctx, out[i].Filename); err == nil {
			out[i].Checksum = info.Checksum
		}
	}
	return out
}

// BatchRename 批量重命名文件。继续处理模式：单条失败不影响其余。
func (c *FileClient) BatchRename(ctx context.Context, operations []BatchRenameOp) ([]BatchOperationResult, error) {
	req := BatchRenameRequest{Operations: operations}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("序列化请求失败: %w", err)
	}
	resp, err := c.doRequest(ctx, "POST", "/api/batch/rename", bytes.NewReader(body), nil)
	if err != nil {
		return nil, fmt.Errorf(errFmtRequestFailed, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return nil, fmt.Errorf("批量重命名失败 (HTTP %d): %s", resp.StatusCode, string(body))
	}
	var result struct {
		Results []BatchOperationResult `json:"results"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf(errFmtParseResponse, err)
	}
	return result.Results, nil
}

// TunnelDo 通过加密隧道发送一个 HTTP 请求。
//
// 使用方式与标准 http.Client.Do 相同。需要先通过 WithTunnel 配置隧道密钥。

// buildUploadHeaders 组装上传请求头（Content-Type/checksum/path/mtime/meta-extra）。
func buildUploadHeaders(mw *multipart.Writer, checksum, remoteClean string, mtimeUnix int64, metaExtra map[string]any) http.Header {
	headers := make(http.Header)
	headers.Set(headerContentType, mw.FormDataContentType())
	headers.Set(headerFileChecksum, checksum)
	headers.Set(httpx.HeaderFilePath, remoteClean)
	headers.Set(headerFileMTime, fmt.Sprintf("%d", mtimeUnix))
	if len(metaExtra) > 0 {
		if hdr, herr := encodeMetaExtraHeader(metaExtra); herr == nil {
			headers.Set(headerFileMetaExtra, hdr)
		}
	}
	return headers
}
