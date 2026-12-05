// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/testutil"
)

// TestClient_Do_SSEFlushIncremental 锁定传统 `/tunnel` 路径的 SSE 增量下发：
// 本地 handler 写出一个小 event + Flush 后仍阻塞（连接不断），客户端必须在 handler
// 返回前读到首块。与 mux 路径（TestTunnel_Serve_SSEFlushDeliversBeforeHandlerReturns）
// 共用 streamRecorder + EncryptStream 的分块/Flush 语义，本用例防止 classic 路径回归。
func TestClient_Do_SSEFlushIncremental(t *testing.T) {
	t.Parallel()

	const keyHex = "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
	key, err := ParseKey(keyHex)
	if err != nil {
		t.Fatalf("ParseKey: %v", err)
	}

	release := make(chan struct{})
	local := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: first\n\n")
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		<-release // 模拟长连接：首块之后 handler 不返回
	})
	ts := httptest.NewServer(withTunnelKey(key, NewLocalHandler(nil, local, nil)))
	defer ts.Close()

	client, err := NewClient(keyHex, ts.URL, 10*time.Second, nil)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), testutil.ScaleTimeout(10*time.Second))
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "/sse", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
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
		t.Fatal("classic /tunnel SSE 首块未在 handler 返回前到达")
	}

	close(release)
	if !strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("Content-Type = %q, want text/event-stream", resp.Header.Get("Content-Type"))
	}
}
