// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"bytes"
	"io"
	"testing"
)

// BenchmarkReadChunkBuffer 对比分块读取的两种写法（4MiB 典型窗口）：
// `io.ReadAll` 指数扩容 vs 精确 make+ReadFull。仅用于量化 alloc/op，不参与 CI 断言。
func BenchmarkReadChunkBuffer(b *testing.B) {
	payload := make([]byte, 4<<20)
	b.Run("io.ReadAll", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			data, err := io.ReadAll(io.LimitReader(bytes.NewReader(payload), int64(len(payload))))
			if err != nil || len(data) != len(payload) {
				b.Fatalf("ReadAll: %v len=%d", err, len(data))
			}
		}
	})
	b.Run("make+ReadFull", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			buf := make([]byte, int64(len(payload)))
			n, err := io.ReadFull(bytes.NewReader(payload), buf)
			if err != nil || n != len(payload) {
				b.Fatalf("ReadFull: %v n=%d", err, n)
			}
		}
	})
}

// BenchmarkChunkBufAllocation 对比 4MiB 分块缓冲的两种来源：make vs 池化（含清零）。
func BenchmarkChunkBufAllocation(b *testing.B) {
	const n = 4 << 20
	b.Run("make", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			buf := make([]byte, n)
			_ = len(buf)
		}
	})
	b.Run("pool", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			p, buf := acquireChunkBuf(n)
			_ = len(buf)
			releaseChunkBuf(p, buf)
		}
	})
}
