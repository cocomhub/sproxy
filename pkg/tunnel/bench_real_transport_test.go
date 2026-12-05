// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tunnel_test

import (
	"context"
	"io"
	"net"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/iostream"
	"github.com/cocomhub/sproxy/pkg/tunnel/mux"
	"github.com/cocomhub/sproxy/pkg/tunnel/xfer/builtin"
)

// BenchmarkTCPMuxRoundTrip64K 用**真实 TCP 传输**（builtin.FromNetConn）跑 mux 回显，
// 供 Receive 缓冲池设计（docs/designs/2026-12-05-transport-receive-buffer-pool.md）的
// alloc_space 门禁取证：xfertest.Pipe 版本的 benchmark 被测试替身自身的分配主导，
// 无法回答「生产 Receive 的 make 占比」。这里每轮 1 次请求 + 1 次回显，恰好各一次
// `tcp.Receive` 的 `make([]byte, n)`。
func BenchmarkTCPMuxRoundTrip64K(b *testing.B) {
	const payloadSize = 32 << 10

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	srvDone := make(chan error, 1)
	go func() {
		conn, aerr := ln.Accept()
		if aerr != nil {
			srvDone <- aerr
			return
		}
		m := mux.New(builtin.FromNetConn(conn), mux.RoleListener)
		defer m.Close()
		s, aerr := m.Accept(context.Background())
		if aerr != nil {
			srvDone <- aerr
			return
		}
		defer s.Close()
		buf := make([]byte, payloadSize)
		for {
			n, rerr := s.Read(buf)
			if n > 0 {
				if _, werr := s.Write(buf[:n]); werr != nil {
					srvDone <- werr
					return
				}
			}
			if rerr != nil {
				srvDone <- nil
				return
			}
		}
	}()

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		b.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	cli := mux.New(builtin.FromNetConn(conn), mux.RoleDialer)
	defer cli.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, err := cli.Open(ctx)
	if err != nil {
		b.Fatalf("open: %v", err)
	}
	defer s.Close()

	payload := make([]byte, payloadSize)
	echo := make([]byte, payloadSize)
	b.SetBytes(payloadSize)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if werr := iostream.WriteFull(s, payload); werr != nil {
			b.Fatalf("write: %v", werr)
		}
		if _, rerr := io.ReadFull(s, echo); rerr != nil {
			b.Fatalf("read: %v", rerr)
		}
	}
	b.StopTimer()

	_ = s.Close()
	_ = cli.Close()
	_ = conn.Close()
	_ = ln.Close()
}
