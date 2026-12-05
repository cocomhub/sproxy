// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package mux_test

import (
	"context"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/iostream"
	"github.com/cocomhub/sproxy/pkg/tunnel/mux"
	"github.com/cocomhub/sproxy/pkg/tunnel/xfer/xfertest"
)

// BenchmarkMuxSmallFramesBurst 测量「小帧持续流」端到端吞吐与溢出计数：
// 1 KiB 帧持续写、对端持续读。用于评估 dataCh 容量（默认 64）对
// 突发小帧场景的影响（容量越小，越早走 pending 溢出路径）。
func BenchmarkMuxSmallFramesBurst(b *testing.B) {
	const frame = 1024
	a, bb := xfertest.Pipe()
	cli := mux.New(a, mux.RoleDialer)
	srv := mux.New(bb, mux.RoleListener)
	defer cli.Close()
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	accepted := make(chan mux.Stream, 1)
	go func() {
		s, err := srv.Accept(ctx)
		if err != nil {
			accepted <- nil
			return
		}
		accepted <- s
		buf := make([]byte, 8*frame)
		for {
			if _, rerr := s.Read(buf); rerr != nil {
				return
			}
		}
	}()

	s, err := cli.Open(ctx)
	if err != nil {
		b.Fatalf("open: %v", err)
	}
	defer s.Close()
	if acc := <-accepted; acc == nil {
		b.Fatal("accept failed")
	} else {
		defer acc.Close()
	}

	payload := make([]byte, frame)
	b.SetBytes(frame)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if werr := iostream.WriteFull(s, payload); werr != nil {
			b.Fatalf("write: %v", werr)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(srv.Metrics().StreamOverflowSpills.Load()), "spills")
}
