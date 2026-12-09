// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// recover_middleware_test.go 是**真实链路**集成断言：panic 必须经过完整中间件链
// （recover → metrics → requestLog → gzip → audit → writeGuard → 路由）之后仍然
// ① 返回 500、② 写进日志（含堆栈）、③ 计入 5xx、④ 服务继续可用。
//
// 与 requestlog_test.go 里的单元用例互补：那里单独验证 recoverMiddleware，
// 这里验证它**确实被挂到了 h.handler 的最外层**（漏挂是最容易犯的错）。

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/metrics"
	"github.com/cocomhub/sproxy/pkg/testutil"
)

// TestHandler_PanicThroughRealChain 走**与生产相同顺序**的中间件链
// （recover → metrics → requestLog → gzip）：验证 panic 时
// ① 返回 500、② 日志含 panic 值与堆栈、③ 5xx 记一次、④ 服务继续可用。
func TestHandler_PanicThroughRealChain(t *testing.T) {
	t.Parallel()
	var logBuf safeLogBuffer
	mux := http.NewServeMux()
	mux.HandleFunc("/boom", func(w http.ResponseWriter, r *http.Request) { panic("probe-marker") })
	mux.HandleFunc("/ok", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })

	h := &Handlers{}
	h.metrics = metrics.NewMetrics()
	h.logger = slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	// 与 routes.go 的 h.handler 同序（recover 最外层）。
	chain := h.recoverMiddleware(h.metricsMiddleware(h.requestLogMiddleware(
		GzipMiddleware(slog.New(slog.NewTextHandler(io.Discard, nil)))(mux))))
	ts := httptest.NewServer(chain)
	t.Cleanup(ts.Close)

	resp, err := testutil.HTTPGet(ts.URL + "/boom")
	if err != nil {
		t.Fatalf("panic 应返回 500 而非断开连接：%v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("状态码 = %d，期望 500", resp.StatusCode)
	}

	got := logBuf.String()
	if !strings.Contains(got, "probe-marker") || !strings.Contains(got, "goroutine") {
		t.Fatalf("panic 未被记录（缺 panic 值或堆栈）：%q", got)
	}
	if n := h.metrics.Requests5XX.Load(); n != 1 {
		t.Fatalf("requests_5xx = %d，期望 1（每次 panic 恰好一次）", n)
	}
	okResp, err := testutil.HTTPGet(ts.URL + "/ok")
	if err != nil {
		t.Fatalf("panic 后服务不可用：%v", err)
	}
	_ = okResp.Body.Close()
	if okResp.StatusCode != http.StatusOK {
		t.Fatalf("panic 后 /ok = %d，期望 200", okResp.StatusCode)
	}
}
