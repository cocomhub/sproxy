// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// range_prefetch.go 定义随机读是否升级为「整块预取并缓存明文」的纯策略判定。
//
// 背景（2026-12-19 真机实测）：此前只要 `Chunk.OrigSize <= BlockletCacheBytes`（默认 64MiB）
// 就把整块明文读入内存缓存——4KiB/64KiB 的孤立冷区间请求会拉取 5–15MB 整块密文并填满
// 缓存池窗口，造成明显放大；而 GCM 的最小认证单位是 blocklet，小范围读应只走
// `readChunkRangeBySegments` 取目标 blocklet 段（+salt），不应整块预取。
//
// 策略：
//   - 块本身不可缓存（超预算/非法）⇒ false；
//   - 请求与块的相交区间覆盖块不足一半 ⇒ false（小 Range/探测/随机 seek 走段读）；
//   - 请求覆盖块 ≥ 一半 ⇒ true（顺序读窗口/整块读保留整块预取与明文缓存复用）。
package secretdata

import "github.com/cocomhub/sproxy/pkg/cryptox/shardseal"

// wholeChunkPrefetchMinNumerator/Denominator 是整块预取的最小覆盖比例（1/2）。
// 只覆盖 chunk 一小部分的 Range 请求不应把整块拉下来。
const (
	wholeChunkPrefetchMinNumerator   = 1
	wholeChunkPrefetchMinDenominator = 2
)

// shouldPrefetchWholeChunk 判断 [offset, end) 的读请求是否允许按整块预取并缓存块明文。
//
// 返回 false 时调用方直接走段级 Range 读（readChunkRangeBytesUncached），不写整块缓存；
// 返回 true 且块 ≤ budget 时保留「整块取回 + blockCache.Put」的快路径。
// 纯函数、不做 I/O，便于单测锁定边界。
func shouldPrefetchWholeChunk(ci shardseal.ChunkInfo, offset, end, budget int64) bool {
	if budget <= 0 || ci.OrigSize <= 0 || ci.OrigSize > budget {
		return false
	}
	lo := max(offset, ci.Offset)
	hi := min(end, ci.Offset+ci.OrigSize)
	if hi <= lo {
		return false
	}
	span := hi - lo
	return span*wholeChunkPrefetchMinDenominator >= ci.OrigSize*wholeChunkPrefetchMinNumerator
}
