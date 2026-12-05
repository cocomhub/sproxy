// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package mux

import "sync"

// payloadPool 复用「已收帧负载」的承载缓冲：mux 用 ReceiveInto 收帧后，负载是固定
// 收帧缓冲的子切片，必须拷进独立块再交给流异步消费；池化把每帧一次 64 KiB 分配
// 降为复用（见 docs/designs/2026-12-05-transport-receive-buffer-pool.md）。
//
// 所有权：getPayloadBuf 返回的 []byte 只在**被消费完**后经 putPayloadBuf 归还
// （stream.Read 在换块时归还）。丢弃/关闭路径不强制归还——宁可池命中率下降，
// 也绝不出现「归还后仍被读」的数据损坏。
var payloadPool = sync.Pool{
	New: func() any {
		b := make([]byte, MaxFramePayload)
		return &b
	},
}

// getPayloadBuf 取一块容量 ≥ n 的负载缓冲（n ≤ MaxFramePayload）。
func getPayloadBuf(n int) []byte {
	p, ok := payloadPool.Get().(*[]byte)
	if !ok || p == nil || cap(*p) < n { // 防御：池被污染时退回分配，绝不越界
		return make([]byte, n)
	}
	return (*p)[:n]
}

// putPayloadBuf 归还负载缓冲；非池化来源（cap 不足）直接忽略。
func putPayloadBuf(b []byte) {
	if cap(b) < MaxFramePayload {
		return
	}
	bb := b[:cap(b)]
	payloadPool.Put(&bb)
}
