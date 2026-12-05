// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tunnel_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/tunnel"
	"github.com/cocomhub/sproxy/pkg/tunnel/mux"
	"github.com/cocomhub/sproxy/pkg/tunnel/xfer/xfertest"
)

// BenchmarkTunnelMuxRequest 测量 mux 隧道**每请求**开销（短连接流模型）：
// 每次 Do 都会 Open 一条新流、写 meta+body、读 meta+body、关闭。用于评估
// 「短命流 per-request 分配」是否是高价值优化点（stream 对象/通道/元数据）。
func BenchmarkTunnelMuxRequest(b *testing.B) {
	for _, size := range []int{1 << 10, 64 << 10} {
		b.Run(fmt.Sprintf("body_%d", size), func(b *testing.B) {
			benchTunnelMuxRequest(b, size)
		})
	}
}

func benchTunnelMuxRequest(b *testing.B, size int) {
	b.Helper()
	a, bb := xfertest.Pipe()
	cliMux := mux.New(a, mux.RoleDialer)
	srvMux := mux.New(bb, mux.RoleListener)
	defer cliMux.Close()
	defer srvMux.Close()

	key := bytes.Repeat([]byte{0x33}, 32)
	cliTun := tunnel.NewTunnel(cliMux, key)
	srvTun := tunnel.NewTunnel(srvMux, key)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	srvErr := make(chan error, 1)
	go func() {
		srvErr <- srvTun.Serve(ctx, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(body)
		}))
	}()

	payload := bytes.Repeat([]byte{0x5a}, size)

	b.SetBytes(int64(size))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		req, rerr0 := http.NewRequestWithContext(ctx, http.MethodPost, "/echo", bytes.NewReader(payload))
		if rerr0 != nil {
			b.Fatal(rerr0)
		}
		resp, err := cliTun.Do(req)
		if err != nil {
			b.Fatalf("Do: %v", err)
		}
		got, rerr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if rerr != nil {
			b.Fatalf("read: %v", rerr)
		}
		if len(got) != size {
			b.Fatalf("got %d bytes, want %d", len(got), size)
		}
	}
	b.StopTimer()
	cancel()
	<-srvErr
}
