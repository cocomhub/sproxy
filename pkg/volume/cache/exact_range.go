// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// exact_range.go 提供**单次范围读不预填窗口缓存**的上下文标记。
//
// 背景：`CachedFS` 默认 `PartWindow` 在 Range miss 时按 4MiB 对齐窗口回源并落 Part 条目，
// 顺序读友好；但 secretdata 小范围随机读经底层只取目标 blocklet 段（外部卷默认
// 256KiB），若缓存层再把 32B/256KiB 的 Range 放大成 4MiB 对齐窗口，会把冷小 Range 的
// 下载/落盘重新放大 4–16 倍（实测 4KiB Range 仍填 4.96MB、64KiB Range 仍填 10.8MB）。
//
// 调用方可为本请求加 `WithExactRangeRead`：可缓存路径的既有命中（整文件/已存在 Part
// 条目）仍照常命中，但**未命中时只直读请求区间、不新建 Part 条目**（复用 PartWhole 的
// 窗口级加载语义），默认行为不变。
package cache

import (
	"context"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

type exactRangeReadKey struct{}

// WithExactRangeRead 返回带「精确区间读（不新建窗口 Part）」标记的 ctx。
// 仅影响该次 Range 读的 miss 回填：仍遵守已缓存条目命中、单飞去重与 fail-open 契约。
func WithExactRangeRead(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, exactRangeReadKey{}, true)
}

// exactRangeReadRequested 报告本次 Range 读是否要求精确区间（不新建窗口 Part）。
func exactRangeReadRequested(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(exactRangeReadKey{}).(bool)
	return v
}

// applyExactRangeDecision 在策略允许缓存（ActionCache）时把精确区间标记映射为 PartWhole：
// 既有整文件/Part 条目命中不变，未命中直读请求区间且不新建 Part。
// 请求级 RangeIntent.ExactRead（单次孤立小范围 HTTP Range）与显式 WithExactRangeRead
// 同口径；顺序提升后的 RequestIntent（PromoteCache）不标记，可正常回填窗口。
func applyExactRangeDecision(ctx context.Context, d Decision) Decision {
	if (exactRangeReadRequested(ctx) || rangeIntentExact(ctx)) && d.Action == ActionCache {
		d.Part = PartWhole
	}
	return d
}

func rangeIntentExact(ctx context.Context) bool {
	in, ok := syncpkg.RangeIntentFrom(ctx)
	return ok && in.ExactRead
}
