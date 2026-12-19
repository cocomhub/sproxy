// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import "context"

// chunkReadLengthKey 是分块下载路径向读取源传递「本次请求长度」的 ctx 键。
// 用途：外部卷 ChunkSource.OpenChunk 据此选择与请求匹配的窗口（小分块/小 Range 不再
// 固定按 4MiB 窗口回源），避免小请求被放大成整窗口；默认缺失时保持原固定窗口行为。
type chunkReadLengthKey struct{}

// WithChunkReadLength 把本次 /download/chunk 的有效读取长度放入 ctx（仅内部/适配层使用）。
func WithChunkReadLength(ctx context.Context, n int64) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, chunkReadLengthKey{}, n)
}

// ChunkReadLengthFrom 取出 WithChunkReadLength 传入的请求长度；未设置/非正值返回 false。
// 供 server/externalsource 适配层按请求长度选择 Range 窗口（不反向依赖装配层）。
func ChunkReadLengthFrom(ctx context.Context) (int64, bool) {
	if ctx == nil {
		return 0, false
	}
	n, _ := ctx.Value(chunkReadLengthKey{}).(int64)
	return n, n > 0
}
