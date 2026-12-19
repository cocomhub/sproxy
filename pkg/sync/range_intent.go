// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

import "context"

// RangeIntent 是**单次 HTTP Range 下载请求**的访问意图（贯穿 ctx 的唯一载体）：
// 由下载入口解析 Range 头并观察顺序访问后注入，供 RangeSeeker 裁剪窗口与
// secretdata/CachedFS 判断是否允许整块预取/窗口 Part 回填。
//
// 零值 = 非 Range/未知（不改变默认行为）。
type RangeIntent struct {
	// Offset 是请求起点（明文/逻辑偏移）；-1 表示后缀区间（起点未知）。
	Offset int64
	// Length 是请求字节数；<=0 表示长度未知（如开放区间在打开前尚不知文件大小）。
	Length int64
	// PromoteCache 表示已观测到相邻顺序访问：允许缓存窗口回填/整块预取。
	PromoteCache bool
	// ExactRead 表示本次请求为孤立小范围：只读目标区间（不预取整块、不新建缓存 Part）。
	ExactRead bool
}

const (
	// RangeIntentEndpointDownload / RangeIntentEndpointChunk 是 RangeIntent 指标的两个端点标签值。
	RangeIntentEndpointDownload = "download"
	RangeIntentEndpointChunk    = "download_chunk"
	// RangeExactMaxBytes 是 `/download` 孤立单区间进入 ExactRead 的最大字节数（/download/chunk
	// 取 `<RangeExactMaxBytes`：4MiB 默认整块 chunk 保持正常缓存）。
	RangeExactMaxBytes = int64(4 << 20)
	// RangeIntentModeExact / ModePromote / ModeNormal / ModeUnknown 是 metrics 的 mode 标签值。
	// unknown = 文件层尚不知请求长度（如开放区间），由外部源归一化时再定性。
	RangeIntentModeExact   = "exact"
	RangeIntentModePromote = "promote"
	RangeIntentModeNormal  = "normal"
	RangeIntentModeUnknown = "unknown"
)

type rangeIntentKey struct{}

// WithRangeIntent 返回携带访问意图的 ctx（nil ctx 时以 Background 兜底）。
func WithRangeIntent(ctx context.Context, intent RangeIntent) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, rangeIntentKey{}, intent)
}

// RangeIntentFrom 读取 ctx 中的访问意图；未设置返回 ok=false。
func RangeIntentFrom(ctx context.Context) (RangeIntent, bool) {
	if ctx == nil {
		return RangeIntent{}, false
	}
	v, ok := ctx.Value(rangeIntentKey{}).(RangeIntent)
	return v, ok
}
