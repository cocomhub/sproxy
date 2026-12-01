// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// hybrid_progress.go 承载子块进度：掩码置位（markSub*）、持久化节流（persistSubMask）、
// 以及分块计划/过滤等纯计算辅助。
package pikpak

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/cocomhub/sproxy/pkg/downloader"
)

// markSubAbs 把全局偏移 start 所在子块标记为已完成（幂等）。
func (d *HybridDownloader) markSubAbs(dc *downloadCtx, start int64) {
	chunkOff := start / dc.chunkSize * dc.chunkSize
	idx := (start - chunkOff) / hybridSubBlockSize
	if idx < 0 || idx >= 64 {
		return
	}
	dc.manifestMu.Lock()
	if dc.masks == nil {
		dc.masks = map[int64]uint64{}
	}
	prev := dc.masks[chunkOff]
	next := prev | (uint64(1) << uint(idx))
	dc.masks[chunkOff] = next
	dc.manifestMu.Unlock()
	if next == prev {
		return // 已标记（重复回调）
	}
	src := manifestSource{ShareID: dc.shareID, FileID: dc.target.ID, Hash: dc.target.Hash, Size: dc.target.Size, URL: dc.sourceURL}
	d.persistSubMask(dc, chunk{offset: chunkOff, length: 0}, next, src)
}

// markSub 记录一个子块区间已完成（位图落盘）；整块完成时转 Chunks + WAL（崩溃恢复跳过）。
func (d *HybridDownloader) markSub(ctx context.Context, dc *downloadCtx, c chunk, run chunk) {
	dc.manifestMu.Lock()
	if dc.masks == nil {
		dc.masks = map[int64]uint64{}
	}
	mask := dc.masks[c.offset]
	first := int((run.offset - c.offset) / hybridSubBlockSize)
	last := int((run.offset + run.length - 1 - c.offset) / hybridSubBlockSize)
	for i := first; i <= last && i < 64; i++ {
		mask |= uint64(1) << uint(i)
	}
	dc.masks[c.offset] = mask
	n := subBitCount(c.length)
	full := (uint64(1) << uint(n)) - 1
	complete := mask&full == full
	dc.manifestMu.Unlock()
	src := manifestSource{ShareID: dc.shareID, FileID: dc.target.ID, Hash: dc.target.Hash, Size: dc.target.Size, URL: dc.sourceURL}
	if complete {
		d.markChunkDone(ctx, dc, c, src) // 整块完成：写 Chunks（并清位图）
		return
	}
	d.persistSubMask(dc, c, mask, src)
}

// persistSubMask 把子块位图写入 manifest（部分完成时；整块完成走 markChunkDone）。
// subMaskPersistEvery 是子块位图**最小写盘间隔**（子块数）：攒够才写盘。
// 崩溃最多丢失这么多子块（≤8MiB）的进度——远优于整 chunk（≤64MiB）重下。
const subMaskPersistEvery = 8

// subMaskPersistInterval 是子块位图的**时间**写盘间隔（二者满足其一即写）。
const subMaskPersistInterval = 5 * time.Second

// persistSubMask 把子块位图写入 manifest（部分完成时；整块完成走 markChunkDone）。
//
// 2026-11-27 性能修复：不再每次全量读盘（见 downloadCtx.manifest 注释），并且**节流写盘**——
// 此前 1MiB 子块 × 64GiB ⇒ 65536 次「读全量 manifest + 写全量 manifest」（写放大数十 GB）。
func (d *HybridDownloader) persistSubMask(dc *downloadCtx, c chunk, mask uint64, src manifestSource) {
	dc.manifestMu.Lock()
	m := d.manifestLocked(dc, src)
	if m.Blocks == nil {
		m.Blocks = map[int64]uint64{}
	}
	m.Blocks[c.offset] = mask
	m.ChunkSize = manifestChunkSize(m, dc)
	m.Source = src
	dc.subDirty++
	if dc.subDirty < subMaskPersistEvery && time.Since(dc.lastPersistAt) < subMaskPersistInterval {
		dc.manifestMu.Unlock()
		return
	}
	dc.subDirty = 0
	dc.lastPersistAt = time.Now()
	if dc.journal == nil {
		// 无 WAL：按节流写 manifest（唯一恢复依据）。
		writeManifest(dc.destPath, m)
		dc.manifestWrites++
		dc.manifestMu.Unlock()
		return
	}
	dc.manifestMu.Unlock()
	// 有 WAL：只追加一条位图记录（锁外，避免 fsync 阻塞其它分片）。
	if jerr := dc.journal.SubBlockDone(context.Background(), c.offset, mask); jerr != nil {
		d.log.Warn("hybrid journal sub-block save failed, fallback to manifest", "offset", c.offset, "err", jerr)
		d.manifestFallback(dc)
		return
	}
	dc.manifestMu.Lock()
	dc.journalWrites++
	dc.manifestMu.Unlock()
}

// manifestLocked 返回 manifest 内存镜像（懒加载；调用方必须持 dc.manifestMu）。
// 磁盘 manifest 与本次源身份不一致（异常路径残留旧源）⇒ 重建空 manifest，不合并旧 chunk。
func (d *HybridDownloader) manifestLocked(dc *downloadCtx, src manifestSource) *hybridManifest {
	if dc.manifest != nil {
		return dc.manifest
	}
	m := loadManifest(dc.destPath)
	if m != nil && !m.SourceMatches(src.ShareID, &ShareFile{ID: src.FileID, Size: src.Size, Hash: src.Hash}) {
		m = nil
	}
	if m == nil {
		m = &hybridManifest{Chunks: map[int64]int64{}, ChunkSize: dc.chunkSize}
	}
	if m.Chunks == nil {
		m.Chunks = map[int64]int64{}
	}
	dc.manifest = m
	return m
}

// manifestChunkSize 返回应记录的 chunk 几何（已有值优先；缺失时用本次几何）。
func manifestChunkSize(m *hybridManifest, dc *downloadCtx) int64 {
	if m.ChunkSize > 0 {
		return m.ChunkSize
	}
	return dc.chunkSize
}

// ensureWorkDir 确保工作文件所在目录存在（WorkPaths 超长名拆出的子目录）。
func ensureWorkDir(working string) error {
	dir := filepath.Dir(working)
	if dir == "" || dir == "." {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("hybrid workdir: %w", err)
	}
	return nil
}

// chunkIndex 返回 chunk offset 对应的编号（0 起，按 offset 升序）。
// 简化：runChunks 里 chunks 已是 offset 升序，记录在 dc.chunkOrder 里。
func (dc *downloadCtx) chunkIndex(offset int64) int {
	for i, off := range dc.chunkOffsets {
		if off == offset {
			return i
		}
	}
	return 0
}

// chunkPhase 发 per-chunk 事件（pikget 逐行显示）。
// src 标识来源链：share（匿名分享直链）/ acct（账号直链，多账号时选中账号名在
// tryMultiAccountChunk 内更新为 acct:<name>）。

// chunkSource 返回 chunk 的来源链标识（share=匿名分享直链；acct=账号直链）。
func (d *HybridDownloader) chunkSource(dc *downloadCtx, c chunk) string {
	if c.offset < dc.shareEnd {
		return "share"
	}
	return "acct"
}

func (d *HybridDownloader) chunkPhase(dc *downloadCtx, idx int, c chunk, phase string, done int64, cerr error) {
	src := "acct"
	if c.offset < dc.shareEnd {
		src = "share"
	}
	d.emitCtxChunk(dc, idx, c, phase, done, src, cerr)
	if dc.chunkProgress == nil {
		return
	}
	dc.chunkProgress(ChunkInfo{
		Index: idx, Offset: c.offset, Length: c.length,
		Source: src, Phase: phase, Done: done, Total: c.length, Err: cerr,
	})
}

// emitCtxChunk 向 ctx 级回调上报通用分块状态（sproxy 云端用于任务级块矩阵）。
func (d *HybridDownloader) emitCtxChunk(dc *downloadCtx, idx int, c chunk, phase string, done int64, src string, cerr error) {
	if dc.onChunk == nil {
		return
	}
	st := downloader.ChunkState{
		Index: idx, Offset: c.offset, Length: c.length,
		Phase: phase, Done: done, Source: src,
	}
	if cerr != nil {
		st.Err = cerr.Error()
	}
	dc.onChunk(st)
}

// filterChunks 过滤掉 manifest 已完成的 chunk（崩溃恢复跳过，分享区免配额不浪费）。
func filterChunks(chunks []chunk, manifest *hybridManifest) []chunk {
	if manifest == nil {
		return chunks
	}
	out := make([]chunk, 0, len(chunks))
	for _, c := range chunks {
		if !manifest.Has(c.offset) {
			out = append(out, c)
		}
	}
	return out
}

// metricsInc 安全更新指标（metrics 可为 nil）。
func (d *HybridDownloader) metricsInc(fn func(m *HybridMetrics)) {
	if d.metrics != nil {
		fn(d.metrics)
	}
}

// chunk 是一个下载分片。
type chunk struct {
	offset int64
	length int64
}

// planChunks 把 [0,total) 切成 chunk（每片独立 Range，WriteAt 写入）。
func planChunks(start, total, shareEnd, chunkSize int64) []chunk {
	var out []chunk
	for off := start; off < total; {
		end := min(off+chunkSize, total)
		out = append(out, chunk{offset: off, length: end - off})
		off = end
	}
	return out
}

// downloadShareChunk 分享段 chunk：直链下载，失败重取直链重试一次，连续两错 → 转账号段。
// 简化：分享区 chunk 已 < shareEnd（416 探测保证 206），不再为 416 重试；
// 仅网络/直链过期错误重试（重新 resolve 新直链）。
