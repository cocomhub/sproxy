// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/metrics"
)

// TestMetricsHandler_PerRouteMetrics 锁定 /metrics 输出 per-route 指标（设计 §2.2）。
func TestMetricsHandler_PerRouteMetrics(t *testing.T) {
	t.Parallel()
	h := &Handlers{}
	h.metrics = metrics.NewMetrics()
	h.metrics.RecordRouteRequest("/api/files", 200, 3*time.Millisecond)

	rec := httptest.NewRecorder()
	h.MetricsHandler(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	out := rec.Body.String()

	for _, want := range []string{
		"# TYPE sproxy_http_requests_total counter",
		`route="/api/files",class="2xx"`,
		"# TYPE sproxy_http_request_duration_seconds histogram",
		`sproxy_http_request_duration_seconds_count{route="/api/files"}`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("/metrics 输出缺少 %q", want)
		}
	}
}

// TestRequestPathLabel_NormalizesInstances 锁定中间件侧标签收敛：
// 同一路由的不同实例必须得到同一标签（高基数防线）。
func TestRequestPathLabel_NormalizesInstances(t *testing.T) {
	t.Parallel()
	a := requestPathLabel(httptest.NewRequest(http.MethodGet, "/s/tokenAAAA", nil))
	b := requestPathLabel(httptest.NewRequest(http.MethodGet, "/s/tokenBBBB", nil))
	if a != b {
		t.Fatalf("不同分享 token 应归一：%q vs %q", a, b)
	}
	// 有 Pattern 时优先用模板（零基数风险）。
	req := httptest.NewRequest(http.MethodGet, "/api/files/sub", nil)
	req.Pattern = "GET /api/files/{subdir...}"
	if got := requestPathLabel(req); got != "/api/files/{subdir...}" {
		t.Fatalf("有 Pattern 时应直接用模板：got %q", got)
	}
}

// TestRenderMuxRejectMetrics 锁定拒流指标的三行输出（进程级，覆盖 xfer listener mux）。
func TestRenderMuxRejectMetrics(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	renderMuxRejectMetrics(&b, 5, 3, 2)
	out := b.String()
	for _, want := range []string{
		"# TYPE sproxy_mux_streams_rejected_total counter",
		"sproxy_mux_streams_rejected_total 5",
		"# TYPE sproxy_mux_streams_rejected_accept_ch_total counter",
		"sproxy_mux_streams_rejected_accept_ch_total 3",
		"# TYPE sproxy_mux_streams_rejected_max_streams_total counter",
		"sproxy_mux_streams_rejected_max_streams_total 2",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("/metrics 拒流输出缺少 %q:\n%s", want, out)
		}
	}
}
