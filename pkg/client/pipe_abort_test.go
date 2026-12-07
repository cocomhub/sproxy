// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package client

// pipe_abort_test.go 钉住「取消即关管道」的唯一实现（2026-12-05 由两份副本收敛）。
//
// 判据的重点是**副作用**：ctx 取消时必须 `CloseWithError(ctx.Err())`，否则 PipeReader
// 侧已放弃时写端会永远阻塞在 Write 上（表现为上传卡死而不是报错）。

import (
	"context"
	"errors"
	"io"
	"testing"
)

func TestPipeAbortIfDone(t *testing.T) {
	t.Parallel()

	t.Run("ctx 未取消：不碰管道", func(t *testing.T) {
		t.Parallel()
		pr, pw := io.Pipe()
		defer func() { _ = pr.Close() }()
		if pipeAbortIfDone(context.Background(), pw) {
			t.Fatal("ctx 未取消时必须返回 false")
		}
		// 管道仍可用（未被关闭）：io.Pipe 是同步管道，必须并发读才不阻塞。
		wrote := make(chan error, 1)
		go func() { _, err := pw.Write([]byte("x")); wrote <- err }()
		buf := make([]byte, 1)
		if _, err := io.ReadFull(pr, buf); err != nil || buf[0] != 'x' {
			t.Fatalf("未取消时管道应可读写: buf=%q err=%v", buf, err)
		}
		if err := <-wrote; err != nil {
			t.Fatalf("未取消时管道应可写: %v", err)
		}
		_ = pw.Close()
	})

	t.Run("ctx 已取消：关闭并带上 ctx 错误", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		pr, pw := io.Pipe()
		defer func() { _ = pr.Close() }()
		if !pipeAbortIfDone(ctx, pw) {
			t.Fatal("ctx 已取消时必须返回 true")
		}
		// 读端必须拿到 ctx.Err()（而不是 EOF 或 nil）。
		if _, err := pr.Read(make([]byte, 1)); !errors.Is(err, context.Canceled) {
			t.Fatalf("读端错误 = %v, want context.Canceled", err)
		}
		// 写端随后写必须立刻报错（不再阻塞）。
		if _, err := pw.Write([]byte("x")); err == nil {
			t.Fatal("关闭后写入必须报错")
		}
	})
}
