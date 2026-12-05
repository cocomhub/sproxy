// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tunnel_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/cocomhub/sproxy/pkg/tunnel"
	"github.com/cocomhub/sproxy/pkg/tunnel/mux"
	"github.com/cocomhub/sproxy/pkg/tunnel/xfer/xfertest"
)

// TestTunnel_Serve_SSEFlushDeliversBeforeHandlerReturns 锁定端到端 SSE 语义：
// handler 写出一个小 event 并 Flush 后（仍阻塞、不返回），客户端必须能立刻读到该
// event——而不是等 64 KiB 聚块或 handler 结束。覆盖 streamRecorder.Flush 与
// StreamEncryptor 的低延迟分块（ReadFull → 逐次 Read）。
func TestTunnel_Serve_SSEFlushDeliversBeforeHandlerReturns(t *testing.T) {
	t.Parallel()

	a, b := xfertest.Pipe()
	cliMux := mux.New(a, mux.RoleDialer)
	srvMux := mux.New(b, mux.RoleListener)
	defer cliMux.Close()
	defer srvMux.Close()

	key := bytes.Repeat([]byte{0x11}, 32)
	cliTun := tunnel.NewTunnel(cliMux, key)
	srvTun := tunnel.NewTunnel(srvMux, key)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	release := make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: first\n\n")
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		<-release // 模拟长连接：首块之后 handler 不返回
	})

	srvErr := make(chan error, 1)
	go func() { srvErr <- srvTun.Serve(ctx, handler) }()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "/sse", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := cliTun.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()

	type readResult struct {
		text string
		err  error
	}
	got := make(chan readResult, 1)
	go func() {
		buf := make([]byte, 64)
		n, rerr := resp.Body.Read(buf)
		got <- readResult{text: string(buf[:n]), err: rerr}
	}()

	select {
	case r := <-got:
		if r.err != nil {
			t.Fatalf("Read: %v", r.err)
		}
		if r.text != "data: first\n\n" {
			t.Fatalf("首块 = %q, want %q", r.text, "data: first\n\n")
		}
	case <-time.After(testutil.ScaleTimeout(3 * time.Second)):
		t.Fatal("SSE 首块未在 handler 返回前到达（被 64 KiB 聚块/无 Flush 卡住）")
	}

	close(release)
	cancel()
	<-srvErr
}
