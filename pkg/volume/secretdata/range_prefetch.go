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

import (
	"context"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	cachepkg "github.com/cocomhub/sproxy/pkg/volume/cache"
)

// wholeChunkPrefetchMinNumerator/Denominator 是整块预取的最小覆盖比例（1/2）。
// 只覆盖 chunk 一小部分的 Range 请求不应把整块拉下来。
const (
	wholeChunkPrefetchMinNumerator   = 1
	wholeChunkPrefetchMinDenominator = 2
)

// exactRangeReadMaxSpan 是「小范围读不预填缓存窗口」的阈值。
// 服务端 /download 的 RangeSeeker 首窗为 256KiB（小 Range/seek 不放大），次窗 512KiB
// 起恢复缓存窗口回填（顺序全量下载仍能落盘缓存）；低于此值的请求即使走底层 Range 也
// 不应让 CachedFS 再放大成 4MiB 对齐窗口 Part。
const exactRangeReadMaxSpan = 512 << 10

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

// prefetchWholeForRequest 在 shouldPrefetchWholeChunk 之上叠加请求级 RangeIntent：
// 孤立小范围 ExactRead（单次 HTTP Range ≤ 精确阈值）即使窗口覆盖半块也不得整块预取/
// 写块缓存；顺序提升（PromoteCache）不置 ExactRead，保持默认按比例判断。
func prefetchWholeForRequest(ctx context.Context, ci shardseal.ChunkInfo, offset, end, budget int64) bool {
	if in, ok := syncpkg.RangeIntentFrom(ctx); ok && in.ExactRead {
		return false
	}
	return shouldPrefetchWholeChunk(ci, offset, end, budget)
}

// shouldUseExactRangeRead 判断请求是否需向缓存层传精确区间标记：仅当「非整块预取路径」
// 且请求跨度属于小范围（<半缓存窗口）时开启；整块预取/大范围顺序读不标记（仍可落窗口）。
// span<=0 或 ≥ 半窗返回 false。
func shouldUseExactRangeRead(offset, end int64, prefetchWhole bool) bool {
	if prefetchWhole {
		return false
	}
	span := end - offset
	return span > 0 && span < exactRangeReadMaxSpan
}

// rangeReadExact 判断本次读是否需向缓存层传精确区间标记：
//   - 请求级 ExactRead（孤立小范围）恒 true；
//   - 请求级 PromoteCache（已识别顺序访问）恒 false（允许 CFS PartWindow 回填）；
//   - 其余按单窗口跨度回退 shouldUseExactRangeRead（零回归）。
func rangeReadExact(ctx context.Context, offset, end int64, prefetchWhole bool) bool {
	if in, ok := syncpkg.RangeIntentFrom(ctx); ok {
		if in.ExactRead {
			return true
		}
		if in.PromoteCache {
			return false
		}
	}
	return shouldUseExactRangeRead(offset, end, prefetchWhole)
}

// rangeReadContext 为需段读的小范围/请求级精确区间加 cache.WithExactRangeRead 标记；
// 大范围/整块预取/顺序提升（无 ExactRead intent）透传原 ctx。
func rangeReadContext(ctx context.Context, offset, end int64, prefetchWhole bool) context.Context {
	if rangeReadExact(ctx, offset, end, prefetchWhole) {
		return cachepkg.WithExactRangeRead(ctx)
	}
	return ctx
}
