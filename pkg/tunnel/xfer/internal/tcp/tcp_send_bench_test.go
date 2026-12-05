// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tcp

import (
	"context"
	"io"
	"net"
	"testing"
)

// BenchmarkConnSend64KiB 测 TCP 传输层 Send 的分配：基线实现每帧拼接 4B 前缀 + payload
// （64 KiB 帧 = 每帧 64 KiB 分配）；改用 net.Buffers 后应接近零分配。
func BenchmarkConnSend64KiB(b *testing.B) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, aerr := ln.Accept()
		if aerr != nil {
			return
		}
		defer c.Close()
		_, _ = io.Copy(io.Discard, c)
	}()

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		b.Fatal(err)
	}
	defer conn.Close()
	xc := FromNetConn(conn)
	payload := make([]byte, 64*1024)

	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := xc.Send(context.Background(), payload); err != nil {
			b.Fatal(err)
		}
	}
}
