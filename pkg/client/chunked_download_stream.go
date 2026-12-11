// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// chunked_download_stream.go 承载**流式写入与输出校验**：单块流式落盘、失败重试、
// 尺寸/零块/校验和验证与 mtime 还原。
package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cocomhub/sproxy/internal/shortid"
	"github.com/cocomhub/sproxy/internal/size"
)

// streamOneChunk 执行一次分块下载尝试并**流式**写入目标文件偏移，返回是否成功。
//
// 内存：旧实现 tryDownloadChunk+writeDownloadChunk 用 io.ReadAll 把整块读进内存再 WriteAt
// ⇒ 峰值 = chunkSize × 并发（自适应 chunk 最大 64MiB × 默认并发 8 ≈ 512MiB）。本实现以
// 32KiB 缓冲边读边 WriteAt 边算 SHA-256，峰值与 chunk 大小无关。
//
// 正确性：本 chunk 独占 [offset, offset+length) 区间（各 chunk 偏移互不重叠），`os.File.WriteAt`
// 并发安全 ⇒ 无需全局锁；流式无法预读全块再校验，改为**写完再校验**，失配返回 false 由重试
// **覆盖重写**同一区间（最终整文件 checksum + 零窗兑底兜底）。
func (c *FileClient) streamOneChunk(ctx context.Context, p downloadChunkParams, urlPath string, offset, length int64) bool {
	if length <= 0 {
		return false
	}
	resp, err := c.doRequest(WithNoClientTimeout(ctx), "GET", urlPath, nil, nil)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	if chunkDownloadDone(p.Done) {
		return false
	}
	// 整文件校验器不一致 ⇒ 远端文件在传输中已换：当前分块坐标属于另一个文件，
	// 立即中止（置位共享标记 + 取消），由上层丢弃断点从零重下（绝不拼接）。
	if cs := resp.Header.Get(headerFileChecksum); cs != "" && p.ExpectChecksum != "" && cs != p.ExpectChecksum {
		if p.Changed != nil {
			p.Changed.Store(true)
		}
		p.Cancel()
		return false
	}

	hasher := sha256.New()
	total, cerr := copyChunkStream(p, resp.Body, offset, length, hasher)
	if cerr != nil {
		return false
	}
	if total != length {
		// 服务端返回长度与请求不符（截断、错位），强制重试以避免写入错块。
		return false
	}
	if serverCS := resp.Header.Get("X-Chunk-Checksum"); serverCS != "" {
		if hex.EncodeToString(hasher.Sum(nil)) != serverCS {
			return false
		}
	}
	c.commitChunkProgress(p, total)
	return true
}

// errChunkAborted 是分块下载被取消（Done 关闭）的哨兵（仅用于提前退出复制循环）。
var errChunkAborted = errors.New("分块下载已取消")

// copyChunkStream 逐 32KiB 把 body 写入 outFile 的 [offset, offset+length) 区间并哈希，
// 返回已写字节数。本 chunk 独占该区间（各 chunk 偏移不重叠），`os.File.WriteAt` 并发安全
// ⇒ 无需全局锁；WriteAt 失败 → Cancel 并返回错误；被取消 → errChunkAborted。
func copyChunkStream(p downloadChunkParams, body io.Reader, offset, length int64, hasher io.Writer) (int64, error) {
	buf := make([]byte, 32<<10)
	off := offset
	var total int64
	limited := io.LimitReader(body, length+1) // 多读 1B 以检出超长
	for {
		n, rerr := limited.Read(buf)
		if n > 0 {
			if _, werr := p.OutFile.WriteAt(buf[:n], off); werr != nil {
				p.Cancel()
				return total, werr
			}
			_, _ = hasher.Write(buf[:n])
			off += int64(n)
			total += int64(n)
			if chunkDownloadDone(p.Done) {
				return total, errChunkAborted
			}
		}
		if rerr == io.EOF {
			return total, nil
		}
		if rerr != nil {
			return total, rerr
		}
	}
}

// commitChunkProgress 在锁内标记续传进度并推进进度回调（文件写入本身无需全局锁）。
func (c *FileClient) commitChunkProgress(p downloadChunkParams, n int64) {
	p.Mu.Lock()
	if p.Resume != nil {
		p.Resume.markChunkDone(p.ChunkIdx)
	}
	*p.Progress += n
	progress := *p.Progress
	p.Mu.Unlock()
	if fn := c.progress(); fn != nil {
		fn("下载", progress, p.FileSize)
	}
}

// retryFailedChunksArgs 是 retryFailedChunks 的参数结构体（S107：参数收敛）。
type retryFailedChunksArgs struct {
	filename       string
	kind           string
	chunkSize      int64
	fileSize       int64
	totalChunks    int
	outFile        *os.File
	mu             *sync.Mutex
	progress       *int64
	failed         *sync.Map
	cancel         context.CancelFunc
	resume         *downloadResume
	expectChecksum string
	changed        *atomic.Bool
}

// retryFailedChunks 串行补拉首轮失败的 chunk（2026-10-23，外部卷稳定性）。
// 每块独立重试 maxRetries 次；仍有失败 ⇒ 返回错误（调用方删输出文件，fail-closed）。
// 串行而非并发：失败通常是网盘瞬时拥塞，串行减少并发压力且便于定位。
func (c *FileClient) retryFailedChunks(ctx context.Context, a retryFailedChunksArgs) error {
	if a.failed == nil {
		return nil
	}
	var pending []int
	a.failed.Range(func(k, _ any) bool {
		if idx, ok := k.(int); ok {
			pending = append(pending, idx)
		}
		return true
	})
	if len(pending) == 0 {
		return nil
	}
	sort.Ints(pending)
	c.logger.Warn("分块下载：首轮存在失败分块，开始串行补拉", "failed", len(pending), "total", a.totalChunks)
	for _, idx := range pending {
		p := downloadChunkParams{
			Filename: a.filename, Kind: a.kind, ChunkIdx: idx,
			ChunkSize: a.chunkSize, FileSize: a.fileSize,
			OutFile: a.outFile, Mu: a.mu, Progress: a.progress,
			Cancel: a.cancel, Done: ctx.Done(), Resume: a.resume,
			ExpectChecksum: a.expectChecksum, Changed: a.changed,
		}
		urlPath := c.buildChunkURL(p)
		offset := int64(idx) * a.chunkSize
		length := chunkLength(p)
		if !c.downloadChunkWithRetry(ctx, p, urlPath, offset, length) {
			return fmt.Errorf("分块下载失败：分块 %d（offset=%d, len=%d）补拉后仍失败（首轮失败 %d 块）",
				idx, offset, length, len(pending))
		}
		a.failed.Delete(idx)
	}
	return nil
}

// verifyOutputSize 校验输出文件大小与远端声明一致（完整性兑底）。
func verifyOutputSize(outputPath string, want int64) error {
	if want <= 0 {
		return nil
	}
	fi, err := os.Stat(outputPath)
	if err != nil {
		return fmt.Errorf("校验下载文件大小失败: %w", err)
	}
	if fi.Size() != want {
		return fmt.Errorf("下载文件大小不符：期望 %d，实际 %d", want, fi.Size())
	}
	return nil
}

// verifyNoHugeZeroRuns 采样检查输出文件是否存在**大段零填充**（2026-10-23：预分配
// Truncate 的洞暴露；外部卷无 checksum 时是静默损坏的最后防线）。逐 256KiB 窗口读，
// 任一窗口全零 ⇒ 判定损坏（正常音视频/二进制几乎不含连续 256KiB 零）。
// verifyNoHugeZeroRuns 采样检查输出文件是否存在**大段零填充**（2026-10-23：预分配
// Truncate 的洞暴露；外部卷无 checksum 时是静默损坏的最后防线）。逐 256KiB 窗口读，
// 任一窗口全零 ⇒ 判定损坏（正常音视频/二进制几乎不含连续 256KiB 零）。
//
// **size<=0 时用实际文件大小**（2026-10-23 关键修复）：流式响应（chunked
// transfer-encoding）无 Content-Length ⇒ size=-1；旧实现直接 return nil ⇒ 截断/零填充
// 完全不被检测（实测 400MB 文件只有前 248MB 有数据却「下载成功」）。
func verifyNoHugeZeroRuns(outputPath string, size int64) error {
	f, err := os.Open(outputPath)
	if err != nil {
		return fmt.Errorf("校验下载内容失败: %w", err)
	}
	defer f.Close()
	if size <= 0 {
		fi, serr := f.Stat()
		if serr != nil {
			return fmt.Errorf("校验下载内容失败: %w", serr)
		}
		size = fi.Size()
	}
	if size <= 0 {
		return nil
	}
	const win = 256 << 10
	buf := make([]byte, win)
	for off := int64(0); off < size; off += win {
		n, rerr := io.ReadFull(f, buf)
		if rerr != nil && rerr != io.EOF && rerr != io.ErrUnexpectedEOF {
			return fmt.Errorf("读取下载文件校验（off=%d）: %w", off, rerr)
		}
		if n == win && allZero(buf) {
			return fmt.Errorf("下载文件校验失败：offset %d 起 256KiB 全零（疑似未写入区域/错位）", off)
		}
	}
	return nil
}

// allZero 判定切片全零。
func allZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

// verifyDownloadChecksum 校验下载后的文件 checksum 是否与预期一致。
func (c *FileClient) verifyDownloadChecksum(outputPath, expectedChecksum string) error {
	if expectedChecksum == "" {
		return nil
	}
	c.logger.Debug("分块下载文件校验", "file_name", outputPath, "checksum", shortid.ShortHash(expectedChecksum))
	localCS, err := calculateChecksum(outputPath)
	if err != nil {
		return fmt.Errorf("计算本地 SHA-256 失败: %w", err)
	}
	if localCS != expectedChecksum {
		return fmt.Errorf("文件校验失败: 服务端 %s, 本地 %s", expectedChecksum, localCS)
	}
	return nil
}

// restoreDownloadModTime 尝试恢复文件的修改时间（非致命错误仅记录日志）。
func (c *FileClient) restoreDownloadModTime(outputPath string, fileModTime int64) {
	if fileModTime <= 0 {
		return
	}
	modTime := time.Unix(0, fileModTime)
	if err := os.Chtimes(outputPath, modTime, modTime); err != nil {
		c.logger.Warn("设置文件时间戳失败", "file_name", outputPath, "error", err)
	}
}

// ChunkedOption 分块上传/下载的可选参数。
type ChunkedOption func(*chunkedOpts)

type chunkedOpts struct {
	chunkSize   int64
	concurrency int
	resume      bool
	kind        string
	metaExtra   map[string]any
	// fileMTime 覆盖上传记录的源文件 mtime（UnixNano；0 = 用本地文件自身）。
	fileMTime int64
}

// WithChunkedChunkSize 设置分块大小。
func WithChunkedChunkSize(size int64) ChunkedOption {
	return func(o *chunkedOpts) {
		o.chunkSize = size
	}
}

// WithChunkedConcurrency 设置并发数。
// 传入 0 或负数时自动调整为 1，避免无缓冲信号量导致死锁。
func WithChunkedConcurrency(n int) ChunkedOption {
	return func(o *chunkedOpts) {
		if n <= 0 {
			n = 1
		}
		o.concurrency = n
	}
}

// WithChunkedMetaExtra 设置随分块 init 携带的自定义元数据（首次会话写入 .meta sidecar）。
// 与 WithMetaExtra 同语义——Upload 自动转分块时必须把后者透传到这里，否则大文件元数据
// 静默丢失（小文件单次上传带得上、大文件带不上 = 路径行为不一致）。
func WithChunkedMetaExtra(extra map[string]any) ChunkedOption {
	return func(o *chunkedOpts) {
		o.metaExtra = extra
	}
}

// WithChunkedResume 启用续传模式。
// WithChunkedMTime 覆盖分块上传记录的源文件 mtime（UnixNano；<=0 = 用本地文件自身）。
//
// E2EE 加密后上传的是临时密文文件（mtime = 加密时刻）⇒ 必须显式传源文件 mtime。
func WithChunkedMTime(unixNano int64) ChunkedOption {
	return func(o *chunkedOpts) { o.fileMTime = unixNano }
}

func WithChunkedResume(enabled bool) ChunkedOption {
	return func(o *chunkedOpts) {
		o.resume = enabled
	}
}

// WithChunkedKind 设置下载 kind（如 "cloud_archive" 下载云任务归档）。
// kind 为空表示普通文件下载。filename 传归档名（单文件名），服务端按 kind 拼接内部目录。
func WithChunkedKind(kind string) ChunkedOption {
	return func(o *chunkedOpts) {
		o.kind = kind
	}
}

// ShouldAutoChunk 判断是否应自动启用分块模式。
func ShouldAutoChunk(fileSize int64) bool {
	return fileSize > size.AutoChunkThreshold
}
