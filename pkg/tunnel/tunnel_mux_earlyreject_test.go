// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"bytes"
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/tunnel/mux"
	"github.com/cocomhub/sproxy/pkg/tunnel/xfer/xfertest"
)

// TestTunnelDo_EarlyRejectDrainsRequestBody 钉住「服务端 handler 未消费请求体就返回」时
// 客户端不得死锁：
//
//	Tunnel.Do 先同步写完请求体再读响应；若服务端早拒绝（如 403）且不读 body，mux 流控
//	窗口耗尽后客户端卡在 Write、服务端已返回——双方互等到客户端超时（xfer 隧道没有
//	net/http 的 256KB drain 兜底）。
//
// 服务端必须在 handler 返回后把剩余 body 有界读掉，使客户端能写完并读到响应。
func TestTunnelDo_EarlyRejectDrainsRequestBody(t *testing.T) {
	t.Parallel()

	a, b := xfertest.Pipe()
	mA := mux.New(a, mux.RoleDialer)
	mB := mux.New(b, mux.RoleListener)
	defer mA.Close()
	defer mB.Close()

	tunA := NewTunnel(mA, nil)
	tunB := NewTunnel(mB, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	srvErr := make(chan error, 1)
	go func() {
		srvErr <- tunB.Serve(ctx, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// 早拒绝：不读 r.Body 直接响应（模拟 requireRole/配额等门禁）。
			w.WriteHeader(http.StatusForbidden)
		}))
	}()

	body := bytes.Repeat([]byte("x"), 2<<20) // 2 MiB > mux 流控窗口
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "/reject", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	resp, err := tunA.Do(req)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Do 失败（早拒绝不得死锁等超时）: %v（耗时 %v）", err, elapsed)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("状态码 = %d, want 403", resp.StatusCode)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("早拒绝应在毫秒级返回，实际耗时 %v（疑似等客户端超时）", elapsed)
	}
	cancel()
	<-srvErr
}

// TestTunnelDo_EarlyRejectOversizedBodyUnblocks 锁定 drain 的**上限**：未消费请求体
// 超过 maxRequestBodyDrain 时关闭流，客户端 Write 立即失败退出——不得无界 drain，
// 也不得永久阻塞。
func TestTunnelDo_EarlyRejectOversizedBodyUnblocks(t *testing.T) {
	t.Parallel()

	a, b := xfertest.Pipe()
	mA := mux.New(a, mux.RoleDialer)
	mB := mux.New(b, mux.RoleListener)
	defer mA.Close()
	defer mB.Close()

	tunA := NewTunnel(mA, nil)
	tunB := NewTunnel(mB, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	srvErr := make(chan error, 1)
	go func() {
		srvErr <- tunB.Serve(ctx, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
		}))
	}()

	body := bytes.Repeat([]byte("x"), maxRequestBodyDrain+2<<20)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "/reject", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	resp, derr := tunA.Do(req)
	elapsed := time.Since(start)
	if elapsed > 5*time.Second {
		t.Fatalf("超上限 body 早拒绝必须在 5s 内返回（不得无界 drain/永久阻塞），耗时 %v", elapsed)
	}
	if derr == nil {
		// 允许客户端恰好写完并读到 403 的竞态结果；关键是不得挂起。
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("状态码 = %d, want 403", resp.StatusCode)
		}
	}
	cancel()
	<-srvErr
}
