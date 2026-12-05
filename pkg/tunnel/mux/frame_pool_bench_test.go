// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package mux

import "testing"

// BenchmarkFrameEncodeAlloc 是帧编码的**分配基线**：EncodeFrame 每次分配 header+payload。
func BenchmarkFrameEncodeAlloc(b *testing.B) {
	payload := make([]byte, MaxFramePayload)
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := EncodeFrame(1, FrameData, payload); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkFrameEncodePooled 是 writeLoop 实际路径：复用 mux.framePool，热路径零分配。
func BenchmarkFrameEncodePooled(b *testing.B) {
	m := &Mux{}
	payload := make([]byte, MaxFramePayload)
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		f := encodeFrameInto(m.getFrameBuf(headerSize+len(payload)), 1, FrameData, payload)
		m.releaseFrameBuf(f)
	}
}
