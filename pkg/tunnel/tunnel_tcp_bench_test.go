// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tunnel_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/tunnel"
	"github.com/cocomhub/sproxy/pkg/tunnel/mux"
	"github.com/cocomhub/sproxy/pkg/tunnel/xfer/builtin"
)

// BenchmarkTunnelTCPRequest 用**真实 TCP 传输**跑加密隧道请求/响应（per-request 流模型），
// 作为生产形态（网络 + 加密 + mux）的分配/CPU 基线；与 xfertest.Pipe 版本对照可区分
// 「测试替身成本」与「真实成本」。
func BenchmarkTunnelTCPRequest(b *testing.B) {
	for _, size := range []int{1 << 10, 64 << 10, 1 << 20} {
		b.Run(fmt.Sprintf("body_%d", size), func(b *testing.B) {
			benchTunnelTCPRequest(b, size, 1)
		})
	}
}

// BenchmarkTunnelTCPRequestConcurrent 用 32 条并发请求流（共享一条 TCP 连接）测量
// 并发下的每流内存/分配（对应 relay 的并发流形态）。
func BenchmarkTunnelTCPRequestConcurrent(b *testing.B) {
	benchTunnelTCPRequest(b, 1<<10, 32)
}

func benchTunnelTCPRequest(b *testing.B, size, concurrency int) {
	b.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	key := bytes.Repeat([]byte{0x44}, 32)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	srvDone := make(chan error, 1)
	go func() {
		conn, aerr := ln.Accept()
		if aerr != nil {
			srvDone <- aerr
			return
		}
		m := mux.New(builtin.FromNetConn(conn), mux.RoleListener)
		defer m.Close()
		srvTun := tunnel.NewTunnel(m, key)
		srvDone <- srvTun.Serve(ctx, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(body)
		}))
	}()

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		b.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	cliMux := mux.New(builtin.FromNetConn(conn), mux.RoleDialer)
	defer cliMux.Close()
	cliTun := tunnel.NewTunnel(cliMux, key)

	payload := bytes.Repeat([]byte{0x5b}, size)
	b.SetBytes(int64(size) * int64(concurrency))
	b.ReportAllocs()
	b.ResetTimer()
	var wg sync.WaitGroup
	errCh := make(chan error, concurrency)
	for range concurrency {
		wg.Go(func() {
			for range b.N {
				req, rerr := http.NewRequestWithContext(ctx, http.MethodPost, "/echo", bytes.NewReader(payload))
				if rerr != nil {
					errCh <- rerr
					return
				}
				resp, derr := cliTun.Do(req)
				if derr != nil {
					errCh <- derr
					return
				}
				got, rerr := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if rerr != nil {
					errCh <- rerr
					return
				}
				if len(got) != size {
					errCh <- fmt.Errorf("got %d bytes, want %d", len(got), size)
					return
				}
			}
		})
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		b.Fatalf("request: %v", e)
	}
	b.StopTimer()
	cancel()
	_ = cliMux.Close()
	if err := <-srvDone; err != nil && ctx.Err() == nil {
		b.Fatalf("serve: %v", err)
	}
}

// BenchmarkTunnelTCPEmptyRequest 测量「空 body」请求的固定开销（open/close 流 +
// metadata 加解密 + 调度），与 1 KiB 请求对比可拆出「固定成本 vs 每字节成本」。
func BenchmarkTunnelTCPEmptyRequest(b *testing.B) {
	benchTunnelTCPRequest(b, 0, 1)
}

// BenchmarkTunnelTCPRequestScaling 测量 1 KiB 请求在并发 1/8/32 下的吞吐与分配，
// 用于判断 mux/加密路径是否随并发线性扩展、是否存在共享争用。
func BenchmarkTunnelTCPRequestScaling(b *testing.B) {
	for _, c := range []int{1, 8, 32} {
		b.Run(fmt.Sprintf("conc_%d", c), func(b *testing.B) {
			benchTunnelTCPRequest(b, 1<<10, c)
		})
	}
}

// BenchmarkMuxStreamOpenClose 测量裸 mux 流生命周期成本（Open + CloseWrite + Close，
// 无数据），隔离流对象/通道分配与状态机开销（不含加密/HTTP）。
func BenchmarkMuxStreamOpenClose(b *testing.B) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	srvDone := make(chan struct{})
	go func() {
		defer close(srvDone)
		conn, aerr := ln.Accept()
		if aerr != nil {
			return
		}
		m := mux.New(builtin.FromNetConn(conn), mux.RoleListener)
		defer m.Close()
		for {
			s, aerr := m.Accept(ctx)
			if aerr != nil {
				return
			}
			go func() {
				buf := make([]byte, 16)
				_, _ = s.Read(buf)
				_ = s.Close()
			}()
		}
	}()

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		b.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	cli := mux.New(builtin.FromNetConn(conn), mux.RoleDialer)
	defer cli.Close()

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		s, oerr := cli.Open(ctx)
		if oerr != nil {
			b.Fatalf("open: %v", oerr)
		}
		if cerr := s.Close(); cerr != nil {
			b.Fatalf("close: %v", cerr)
		}
	}
	b.StopTimer()
	cancel()
	_ = cli.Close()
	<-srvDone
}
