// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"io"
)

// pipeAbortIfDone 在 ctx 已取消时关闭 PipeWriter（带上 ctx 的错误）并返回 true，
// 让上游写循环立刻收手 —— 否则 PipeReader 侧已放弃时，写端会永远阻塞在 Write 上。
//
// 唯一实现（2026-12-05 收敛）：此前上传路径有两份逐字相同的副本
// （`chunked_uploader.go#chunkPipeAborted` 与 `client_ops.go#uploadContextAborted`），
// 名字不同导致「同一语义两处维护」。
func pipeAbortIfDone(ctx context.Context, pw *io.PipeWriter) bool {
	select {
	case <-ctx.Done():
		pw.CloseWithError(ctx.Err())
		return true
	default:
		return false
	}
}
