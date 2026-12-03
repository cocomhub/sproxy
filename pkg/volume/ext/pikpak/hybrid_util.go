// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// hybrid_util.go 承载工具与数据结构：sha256 hasher、预分配、候选文件挑选、
// ChunkInfo、hybridManifest 及其加载/匹配。
package pikpak

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"time"
)

// discardWriter 是 sink 包装目标（文件已直接写盘，sink 只做记账，无需实际写）。
type discardWriter struct{}

// Write 丢弃内容（仅触发 sink 记账）。
func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }

// preallocate 预分配文件（os.Truncate → sparse，不占实际空间直到写入）。
func preallocate(path string, size int64) error {
	// 🔴 Critical 修复：崩溃恢复彻底失效——os.Create 的 O_TRUNC 会**清空已有文件**，
	// 而它在 loadValidManifest 之前执行 → 恢复时已下 chunk 先被清零、又被 manifest 跳过
	// → 文件残缺（hash 存在报错 / hash 缺失静默零洞损坏）。
	// 改用 O_RDWR|O_CREATE（不清零），Truncate(total) 预分配；新下载路径也被全量 chunk
	// 覆盖，无副作用；崩溃恢复则保留已下字节供续传。
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Truncate(size)
}

// pickLargestShareFile 挑最大的视频文件（复用 pickLargestVideo 语义）。
func pickLargestShareFile(files []ShareFile) *ShareFile {
	// 修复（🟡5）：实际筛视频文件（Kind=drive#file + 视频扩展）——此前只按 size 选最大
	// （I3 空锁：Kind 已解析未使用，多文件分享可能选到图片/文件夹）。
	if best := largestVideoFile(files); best != nil {
		return best
	}
	// 兜底：无视频文件时取最大文件（保持兼容单文件分享）
	return largestAnyFile(files)
}

// largestVideoFile 挑最大的视频文件（drive#file + 视频扩展）。
func largestVideoFile(files []ShareFile) *ShareFile {
	var best *ShareFile
	for i := range files {
		if files[i].Kind != "" && files[i].Kind != driveKindFile {
			continue
		}
		if !hasVideoExt(files[i].Name) {
			continue
		}
		if best == nil || files[i].Size > best.Size {
			best = &files[i]
		}
	}
	return best
}

// largestAnyFile 挑最大的普通文件（兜底：无视频时）。
func largestAnyFile(files []ShareFile) *ShareFile {
	var best *ShareFile
	for i := range files {
		if files[i].Kind == "" || files[i].Kind == driveKindFile {
			if best == nil || files[i].Size > best.Size {
				best = &files[i]
			}
		}
	}
	return best
}

// newSHA256 创建 SHA-256 hash（结果 hex）。
func newSHA256() *sha256Hasher { return &sha256Hasher{h: sha256.New()} }

type sha256Hasher struct {
	h interface {
		Write(p []byte) (int, error)
		Sum(b []byte) []byte
	}
}

// Write 实现 io.Writer。
func (s *sha256Hasher) Write(p []byte) (int, error) { return s.h.Write(p) }

// Hex 返回 hex 编码摘要。
func (s *sha256Hasher) Hex() string { return hex.EncodeToString(s.h.Sum(nil)) }

// probeBoundary 委托领域能力 ProbeAnonymousLimit（唯一实现；CLI 亦可直接调用）。
// 探测失败返回错误（调用方按保守比例回退）。
func (d *HybridDownloader) probeBoundary(ctx context.Context, link string, total int64) (int64, error) {
	return anonLimitProber{client: d.client}.probe(ctx, link, total)
}

// ChunkInfo 是单个分片（worker）的进度信息，per-chunk 回调传递。
// Source 标识该 chunk 由哪条链下载：share（匿名分享直链）/ acct:<name>（账号直链）。
// Phase: pending / downloading / done / failed。
type ChunkInfo struct {
	Index  int    // chunk 编号（0 起，按 offset 排序）
	Offset int64  // 文件偏移
	Length int64  // chunk 大小
	Source string // share / acct:<账号名> / acct（单账号）
	Phase  string // pending / downloading / done / failed
	Done   int64  // 该 chunk 已下字节
	Total  int64  // 该 chunk 总字节
	Err    error  // failed 时错误（nil 表示非失败）
}

// ChunkProgressFunc 是 per-chunk 进度回调（pikget 用于逐行显示每个分片）。
type ChunkProgressFunc func(info ChunkInfo)

// hybridManifest 是分片下载完成清单（崩溃恢复用）。
type hybridManifest struct {
	Total    int64           `json:"total"`
	ShareEnd int64           `json:"share_end"`
	Chunks   map[int64]int64 `json:"chunks"` // offset → length（**整块**完成）
	// Blocks 是子块位图（1MiB/位，最多 64 位/chunk）：offset → 已完成子块掩码。
	// 续传只重下未置位子块；旧 manifest 无此字段 ⇒ 掩码 0 = 整块未完成（零回归）。
	Blocks map[int64]uint64 `json:"blocks,omitempty"`
	// ChunkSize 记录分片几何（续传必须沿用同一几何，否则 offset 对不上会跳过错误区间）。
	// 0 = 旧 manifest（按 legacyDefaultChunkSize 解释）。
	ChunkSize int64          `json:"chunk_size,omitempty"`
	Source    manifestSource `json:"source"`
}

// manifestSource 记录源分享身份（C4：恢复时校验源一致，否则全量重下）。
type manifestSource struct {
	ShareID string `json:"share_id"`
	FileID  string `json:"file_id"`
	Hash    string `json:"hash"`
	Size    int64  `json:"size"`
	// URL 是原始分享 URL（含 token 时原样保留）——**仅供 CLI 恢复用**（rebuild 免重输 URL）。
	// 不参与 SourceMatches 判定（同一分享可有多种 URL 形态，且旧 manifest 无此字段）。
	URL string `json:"url,omitempty"`
}

// loadManifest 读取 manifest（不存在返回 nil）。
func loadManifest(destPath string) *hybridManifest {
	path := ManifestPath(destPath)
	// 原子写的 tmp 残留（写途中崩溃）先清掉，避免误导人/占用空间。
	_ = os.Remove(path + manifestTmpSuffix)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var m hybridManifest
	if json.Unmarshal(data, &m) != nil || m.Chunks == nil {
		// 损坏（含旧版本截断残留）：归档为 .stale 留证据，再按"无进度"处理（全量重下）。
		// 不归档会反复解析同一个坏文件，且掩盖"曾经写过半截"的事实（2026-11-27 审查）。
		if len(data) > 0 {
			_ = os.Rename(path, StaleManifestPath(destPath)) // 仅留证据：失败也按「无进度」全量重下
		}
		return nil
	}
	return &m
}

// SourceMatches 判断 manifest 源身份与当前目标一致（C4）。
func (m *hybridManifest) SourceMatches(shareID string, target *ShareFile) bool {
	if m == nil {
		return false
	}
	if m.Source.ShareID != shareID || m.Source.FileID != target.ID {
		return false
	}
	if m.Source.Size != target.Size {
		return false
	}
	if m.Source.Hash != "" && target.Hash != "" && m.Source.Hash != target.Hash {
		return false
	}
	return true
}

// Has 判断 chunk（offset）是否已完成。
func (m *hybridManifest) Has(offset int64) bool {
	if m == nil {
		return false
	}
	_, ok := m.Chunks[offset]
	return ok
}

// initManifest 创建并落盘初始 manifest（空 Chunks + 源身份）——
// 下载开始即与 .hybrid.downloading 配套出现，中断/立即退出也两个文件都在。
func (d *HybridDownloader) initManifest(dc *downloadCtx, shareEnd, chunkSize int64) *hybridManifest {
	m := &hybridManifest{
		Total: dc.currentTotal, ShareEnd: shareEnd, ChunkSize: chunkSize,
		Chunks: map[int64]int64{},
		Source: manifestSource{ShareID: dc.shareID, FileID: dc.target.ID, Hash: dc.target.Hash, Size: dc.target.Size, URL: dc.sourceURL},
	}
	writeManifest(dc.destPath, m)
	return m
}

// sourceModTime 返回源文件修改时间：优先提供方带外 modified，其次 created；
// 都未知时回落 fallback（下载开始时刻——**不是**完成时刻，避免时间语义漂移），
// 仍未设置则取当前时刻。用户裁定 2026-10-28：不得用「下载完成时刻」冒充源时间。
func sourceModTime(target *ShareFile, fallback time.Time) time.Time {
	if target != nil {
		if !target.ModifiedTime.IsZero() {
			return target.ModifiedTime
		}
		if !target.CreatedTime.IsZero() {
			return target.CreatedTime
		}
	}
	if !fallback.IsZero() {
		return fallback
	}
	return time.Now()
}

// sourceCreatedTime 返回源文件创建时间（未知 → 零值，消费方不得顶替）。
func sourceCreatedTime(target *ShareFile) time.Time {
	if target == nil {
		return time.Time{}
	}
	return target.CreatedTime
}

// averageBPS 平均带宽（字节/秒）；任一时刻为零或耗时为 0 → 0（不编造）。
func averageBPS(start, end time.Time, total int64) int64 {
	if start.IsZero() || end.IsZero() || total <= 0 {
		return 0
	}
	secs := end.Sub(start).Seconds()
	if secs <= 0 {
		return 0
	}
	return int64(float64(total) / secs)
}
