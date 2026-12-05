// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package mux

import "testing"

// TestPayloadPoolSentinel 锁定池化负载的 cap 哨兵不变量（stream 依赖它区分是否归还）：
// 池化块 cap == MaxFramePayload+1；真实收帧缓冲解出的 payload（≤ MaxFramePayload）不得误判。
func TestPayloadPoolSentinel(t *testing.T) {
	t.Parallel()

	b := getPayloadBuf(100)
	if cap(b) != MaxFramePayload+1 {
		t.Fatalf("池化块 cap = %d, want %d", cap(b), MaxFramePayload+1)
	}
	if !isPooledPayload(b) {
		t.Fatal("池化块应被识别为 pooled")
	}
	putPayloadBuf(b)

	// 最大 mux 帧（header + MaxFramePayload）解出的 payload：cap 至多 MaxFramePayload。
	raw, err := EncodeFrame(1, FrameData, make([]byte, MaxFramePayload))
	if err != nil {
		t.Fatalf("EncodeFrame: %v", err)
	}
	_, _, payload, err := DecodeFrameView(raw)
	if err != nil {
		t.Fatalf("DecodeFrameView: %v", err)
	}
	if isPooledPayload(payload) {
		t.Fatalf("收帧缓冲子切片被误判为 pooled（cap=%d）", cap(payload))
	}
	// 普通小切片也不是 pooled。
	if isPooledPayload(make([]byte, 8)) {
		t.Fatal("普通切片被误判为 pooled")
	}
}
