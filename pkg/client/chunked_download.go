// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// chunked_download.go 承载 **FileClient 的分块下载**：参数准备、断点加载、分块循环、
// 单块重试与进度提交。
package client

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

// ChunkedDownload 分块下载文件，支持并行下载和 checksum 校验。
func (c *FileClient) ChunkedDownload(ctx context.Context, filename, outputPath string, opts ...ChunkedOption) error {
	params := getDownloadParams(c, opts...)
	prep, err := c.prepareChunkedDownload(ctx, filename, outputPath, params)
	if err != nil {
		return err
	}
	outputPath, fileSize, chunkSize, totalChunks, expectedChecksum, fileModTime :=
		prep.outputPath, prep.fileSize, prep.chunkSize, prep.totalChunks, prep.checksum, prep.modTime

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// **原子提交（2026-12-03）**：全部写入 `<output>.part`，只有「全部块成功 + 完整性校验
	// 通过」才 `os.Rename` 为最终名。这样即使进程被 SIGKILL（defer 走不到）也不会在最终
	// 路径上留下「大小正确、内容含零洞」的半成品被下游误用。
	partialPath := outputPath + downloadPartialSuffix

	// 断点续传（WithChunkedResume）：复用已完成分块位图；未启用时 resume 为 nil（零回归）。
	resume, resumed := c.loadChunkResume(filename, params.kind, prep, params.resume)
	outFile, err := c.openChunkDownloadFile(partialPath, fileSize, resumed)
	if err != nil {
		return err
	}
	defer outFile.Close()

	// 失败时自动清理不完整工作文件（仅未启用续传时；续传需保留 .part + sidecar）。
	defer func() {
		if ctx.Err() != nil && resume == nil {
			outFile.Close()
			os.Remove(partialPath)
		}
	}()

	// 「远端文件已变化」共享标记：任一分块发现整文件校验器与期望不符即置位并中止整轮
	// 下载，由上层（downloadTo）丢弃断点从零重下（绝不拼接不同文件的分块）。
	changed := &atomic.Bool{}

	// 并行下载 + 失败补拉（2026-10-23 抽离，降 gocognit）。
	if err := c.runChunkedDownload(ctx, runChunkedArgs{
		filename: filename, kind: params.kind, chunkSize: chunkSize, fileSize: fileSize,
		totalChunks: totalChunks, concurrency: params.concurrency,
		outFile: outFile, cancel: cancel, resume: resume,
		expectChecksum: expectedChecksum, changed: changed,
	}); err != nil {
		if resume != nil {
			resume.save()
		} else {
			os.Remove(partialPath)
		}
		return err
	}

	// **完整性兑底（2026-10-23）**：外部卷无 X-File-Checksum 时旧行为静默放过损坏文件。
	// 校验不过 ⇒ 已收内容不属于同一文件（换文件/错位/损坏）⇒ 标记后由 downloadTo 从零重下。
	if err := c.verifyChunkedOutput(partialPath, fileSize, expectedChecksum); err != nil {
		cancel()
		os.Remove(partialPath)
		removeDownloadResumeState(partialPath)
		return fmt.Errorf("%w: %w", errRemoteFileChanged, err)
	}

	// 关句柄 → 原子提交（Windows 上 rename 前必须先关闭目标文件句柄）。
	if cerr := outFile.Close(); cerr != nil {
		os.Remove(partialPath)
		return fmt.Errorf("关闭下载文件失败: %w", cerr)
	}
	if rerr := os.Rename(partialPath, outputPath); rerr != nil {
		os.Remove(partialPath)
		return fmt.Errorf("原子提交输出文件失败: %w", rerr)
	}

	if resume != nil {
		resume.finish()
	}
	c.restoreDownloadModTime(outputPath, fileModTime)

	c.logger.Info("分块下载完成", "file_name", outputPath, "resumed", resumed)
	return nil
}

// loadChunkResume 装载分块续传跟踪器：resume=false 返回 (nil,false)；resume=true 时若
// 既有 sidecar 与当前远端（身份/分块策略）一致且本地文件大小吻合则续传，否则从头开始。
func (c *FileClient) loadChunkResume(filename, kind string, prep *chunkedDownloadPrep, resume bool) (*downloadResume, bool) {
	if !resume {
		return nil, false
	}
	// 续传的工作文件是 `<output>.part`（原子提交口径，2026-12-03）：sidecar 与位图都绑在它上面。
	partial := prep.outputPath + downloadPartialSuffix
	if st, ok := loadDownloadResumeState(partial); ok &&
		st.downloadResumeMatches(filename, kind, prep.fileSize, prep.checksum, prep.modTime, prep.chunkSize) {
		if fi, serr := os.Stat(partial); serr == nil && fi.Size() == prep.fileSize {
			c.logger.Info("分块下载续传：复用已完成分块", "file_name", partial)
			return newChunkedResume(partial, *st, prep.totalChunks), true
		}
	}
	_ = os.Remove(partial)
	removeDownloadResumeState(partial)
	return newChunkedResume(partial, downloadResumeState{
		Filename: filename, Kind: kind, Size: prep.fileSize, Checksum: prep.checksum, MTime: prep.modTime, ChunkSize: prep.chunkSize,
	}, prep.totalChunks), false
}

// openChunkDownloadFile 打开分块下载输出文件：resumed 时保留已收内容与大小，否则
// 截断并预分配到 fileSize（预分配的洞由收尾零窗兑底/逐块校验负责）。
func (c *FileClient) openChunkDownloadFile(outputPath string, fileSize int64, resumed bool) (*os.File, error) {
	flags := os.O_RDWR | os.O_CREATE
	if !resumed {
		flags |= os.O_TRUNC
	}
	outFile, err := os.OpenFile(outputPath, flags, 0o644)
	if err != nil {
		return nil, fmt.Errorf("创建文件失败: %w", err)
	}
	if !resumed {
		if terr := outFile.Truncate(fileSize); terr != nil {
			outFile.Close()
			return nil, fmt.Errorf("预分配空间失败: %w", terr)
		}
	}
	return outFile, nil
}

// chunkedDownloadPrep 是 ChunkedDownload 的准备结果（S107：返回值收敛）。
type chunkedDownloadPrep struct {
	outputPath  string
	fileSize    int64
	chunkSize   int64
	totalChunks int
	checksum    string
	modTime     int64
}

// prepareChunkedDownload 做路径校验/解析、远端 Stat、分块大小计算与父目录创建
// （2026-10-23 从 ChunkedDownload 抽离，降 gocognit）。
func (c *FileClient) prepareChunkedDownload(ctx context.Context, filename, outputPath string, params *downloadParams) (*chunkedDownloadPrep, error) {
	if containsPathTraversal(filename) {
		return nil, fmt.Errorf("文件名不能包含路径穿越符 '..'")
	}
	resolved, err := resolveOutputPath(filename, outputPath)
	if err != nil {
		return nil, err
	}
	fileSize, checksum, modTime, err := getFileStat(ctx, c, filename, params.kind)
	if err != nil {
		return nil, err
	}
	chunkSize := calcChunkSize(fileSize, params.chunkSize, params.maxChunk)
	if mkdirErr := os.MkdirAll(filepath.Dir(resolved), 0o755); mkdirErr != nil {
		return nil, fmt.Errorf("创建父目录失败: %w", mkdirErr)
	}
	return &chunkedDownloadPrep{
		outputPath:  resolved,
		fileSize:    fileSize,
		chunkSize:   chunkSize,
		totalChunks: int((fileSize + chunkSize - 1) / chunkSize),
		checksum:    checksum,
		modTime:     modTime,
	}, nil
}

// runChunkedArgs 是 runChunkedDownload 的参数结构体（S107：参数收敛）。
type runChunkedArgs struct {
	filename       string
	kind           string
	chunkSize      int64
	fileSize       int64
	totalChunks    int
	concurrency    int
	outFile        *os.File
	cancel         context.CancelFunc
	resume         *downloadResume
	expectChecksum string
	changed        *atomic.Bool
}

// runChunkedDownload 并发下载全部分块，并对首轮失败的块串行补拉（2026-10-23 抽离，
// 降 gocognit）。单块失败**不取消全局**（旧实现 p.Cancel 会拖垮在途 chunk 并静默产出
// 零填充文件）；补拉后仍失败 ⇒ 返回错误由调用方 fail-closed 删文件。
func (c *FileClient) runChunkedDownload(ctx context.Context, a runChunkedArgs) error {
	var (
		mu       sync.Mutex
		progress int64
		wg       sync.WaitGroup
		failed   sync.Map // chunkIdx → struct{}（重试耗尽的 chunk）
	)
	conc := a.concurrency
	if conc <= 0 {
		conc = 1
	}
	sem := make(chan struct{}, conc)
	for i := range a.totalChunks {
		if a.resume != nil && a.resume.isChunkDone(i) {
			// 续传：已完成分块不再下载，但仍计入进度（体现续传已收字节）。
			skipped := chunkLength(downloadChunkParams{ChunkIdx: i, ChunkSize: a.chunkSize, FileSize: a.fileSize})
			mu.Lock()
			progress += skipped
			mu.Unlock()
			continue
		}
		sem <- struct{}{}
		wg.Add(1)
		go func(chunkIdx int) {
			defer wg.Done()
			defer func() { <-sem }()
			c.downloadOneChunk(ctx, downloadChunkParams{
				Filename:  a.filename,
				Kind:      a.kind,
				ChunkIdx:  chunkIdx,
				ChunkSize: a.chunkSize,
				FileSize:  a.fileSize,
				OutFile:   a.outFile,
				Mu:        &mu,
				Progress:  &progress,
				Cancel:    a.cancel, Done: ctx.Done(),
				Failed:         &failed,
				Resume:         a.resume,
				ExpectChecksum: a.expectChecksum,
				Changed:        a.changed,
			})
		}(i)
	}
	wg.Wait()
	if a.changed != nil && a.changed.Load() {
		return fmt.Errorf("%w: 分块下载期间远端文件已变化", errRemoteFileChanged)
	}
	if ctx.Err() != nil {
		return fmt.Errorf("分块下载失败: %w", ctx.Err())
	}
	return c.retryFailedChunks(ctx, retryFailedChunksArgs{
		filename: a.filename, kind: a.kind, chunkSize: a.chunkSize, fileSize: a.fileSize,
		totalChunks: a.totalChunks, outFile: a.outFile, mu: &mu, progress: &progress,
		failed: &failed, cancel: a.cancel, resume: a.resume,
		expectChecksum: a.expectChecksum, changed: a.changed,
	})
}

// verifyChunkedOutput 是分块下载的完整性收尾（2026-10-23 抽离，降 gocognit）：
// 大小一致 → （无 checksum 时）大段零窗检测 → checksum 比对（有则必验）。
func (c *FileClient) verifyChunkedOutput(outputPath string, fileSize int64, expectedChecksum string) error {
	if err := verifyOutputSize(outputPath, fileSize); err != nil {
		return err
	}
	if expectedChecksum == "" {
		return verifyNoHugeZeroRuns(outputPath, fileSize)
	}
	return c.verifyDownloadChecksum(outputPath, expectedChecksum)
}

// downloadOneChunk 下载单个分块并写入文件指定偏移位置，内部包含重试逻辑。
//
// **2026-10-23 修复（静默损坏根因）**：旧实现失败后 `p.Cancel()` 取消整个下载 ctx ⇒
// 其它在途 chunk 全部 500（服务端 ctx canceled），输出文件（已 Truncate 零填充）残留
// 洞且 checksum 缺失时不删 ⇒ 静默产出损坏文件。现改为：重试耗尽 → 记录到 Failed 桶，
// **不取消全局**；主流程收尾对失败 chunk 单独补拉，仍失败才 fail-closed。
func (c *FileClient) downloadOneChunk(ctx context.Context, p downloadChunkParams) {
	urlPath := c.buildChunkURL(p)
	length := chunkLength(p)
	offset := int64(p.ChunkIdx) * int64(p.ChunkSize)
	if c.downloadChunkWithRetry(ctx, p, urlPath, offset, length) {
		return
	}
	if p.Failed != nil {
		p.Failed.Store(p.ChunkIdx, struct{}{})
		c.logger.WarnContext(ctx, "分块下载失败（待收尾重试）", "chunk", p.ChunkIdx,
			"offset", offset, "length", length)
		return
	}
	if !chunkDownloadDone(p.Done) {
		p.Cancel()
	}
}

// buildChunkURL 拼装单个分块下载请求路径（含 kind/volume 参数）。
func (c *FileClient) buildChunkURL(p downloadChunkParams) string {
	offset := int64(p.ChunkIdx) * int64(p.ChunkSize)
	length := chunkLength(p)
	urlPath := fmt.Sprintf("/download/chunk?filename=%s&offset=%d&length=%d",
		url.QueryEscape(p.Filename), offset, length)
	if p.Kind != "" {
		urlPath += "&kind=" + url.QueryEscape(p.Kind)
	} else {
		urlPath += c.volumeQueryPart()
	}
	return urlPath
}

// chunkLength 返回当前分块的实际长度（末块按文件剩余字节截断）。
func chunkLength(p downloadChunkParams) int64 {
	offset := int64(p.ChunkIdx) * int64(p.ChunkSize)
	length := p.ChunkSize
	if offset+length > p.FileSize {
		length = p.FileSize - offset
	}
	return length
}

// downloadChunkWithRetry 带退避重试下载一个分块；成功写入返回 true，失败返回 false。
// 每次尝试**流式写入目标偏移**（见 streamOneChunk），不再把整块读入内存。
func (c *FileClient) downloadChunkWithRetry(ctx context.Context, p downloadChunkParams, urlPath string, offset, length int64) bool {
	baseDelay := 500 * time.Millisecond
	for attempt := range maxRetries {
		if chunkDownloadDone(p.Done) {
			return false
		}
		if c.streamOneChunk(ctx, p, urlPath, offset, length) {
			return true
		}
		if attempt >= maxRetries-1 {
			break
		}
		if !chunkDownloadSleep(ctx, baseDelay*(1<<attempt)) {
			return false
		}
	}
	return false
}

// chunkDownloadDone 检查下载是否已被取消（关闭则返回 true）。
func chunkDownloadDone(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}

// chunkDownloadSleep 退避休眠，ctx 取消时返回 false。
func chunkDownloadSleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-time.After(d):
		return true
	case <-ctx.Done():
		return false
	}
}
