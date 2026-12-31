// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/netutil"
	"github.com/cocomhub/sproxy/pkg/server/metrics"
	"github.com/cocomhub/sproxy/pkg/testutil"
)

// newTestServerWithMetrics 创建带 Metrics 的测试服务器，并挂载 /metrics 路由。
func newTestServerWithMetrics(t *testing.T) (*httptest.Server, *Handlers) {
	t.Helper()
	tmpDir := t.TempDir()
	cfg := Default()
	cfg.StorageRoot = tmpDir
	var cfgPtr atomic.Pointer[Config]
	cfgPtr.Store(cfg)

	m := metrics.NewMetrics()
	h := &Handlers{
		cfgPtr:  &cfgPtr,
		version: "test",
		buildAt: "test",
		logger:  slog.Default(),
		metrics: m,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /upload", h.ensureFileopsService().Upload)
	mux.HandleFunc("GET /download", h.ensureFileopsService().Download)
	mux.HandleFunc("POST /delete", h.ensureFileopsService().Delete)
	mux.HandleFunc("GET /metrics", h.MetricsHandler)

	ts := httptest.NewServer(h.metricsMiddleware(mux))
	t.Cleanup(ts.Close)
	return ts, h
}

// metricsHTTPClient 返回独立连接池的 client（禁 http.DefaultClient：并行用例
// 的 ts.Close() 会打断其它用例在途 idle 连接——硬规则 17）。
func metricsHTTPClient() *http.Client {
	return &http.Client{Transport: netutil.IsolatedTransport()}
}

func TestMetricsHandler_Empty(t *testing.T) {
	t.Parallel()
	ts, _ := newTestServerWithMetrics(t)
	resp, err := metricsHTTPClient().Get(ts.URL + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("want 200, got %d", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "sproxy_requests_total") {
		t.Errorf("response missing sproxy_requests_total:\n%s", body)
	}
}

func TestMetrics_RecordRequest(t *testing.T) {
	t.Parallel()
	m := metrics.NewMetrics()
	m.RecordRequest(200)
	m.RecordRequest(201)
	m.RecordRequest(404)
	m.RecordRequest(500)

	if got := m.RequestsTotal.Load(); got != 4 {
		t.Errorf("RequestsTotal: want 4, got %d", got)
	}
	if got := m.Requests2XX.Load(); got != 2 {
		t.Errorf("Requests2XX: want 2, got %d", got)
	}
	if got := m.Requests4XX.Load(); got != 1 {
		t.Errorf("Requests4XX: want 1, got %d", got)
	}
	if got := m.Requests5XX.Load(); got != 1 {
		t.Errorf("Requests5XX: want 1, got %d", got)
	}
}

func TestMetrics_RecordUploadDownloadDelete(t *testing.T) {
	t.Parallel()
	m := metrics.NewMetrics()
	m.RecordUpload(1024)
	m.RecordUpload(2048)
	m.RecordDownload(512)
	m.RecordDelete()

	if got := m.FilesUploaded.Load(); got != 2 {
		t.Errorf("FilesUploaded: want 2, got %d", got)
	}
	if got := m.BytesUploaded.Load(); got != 3072 {
		t.Errorf("BytesUploaded: want 3072, got %d", got)
	}
	if got := m.FilesDownloaded.Load(); got != 1 {
		t.Errorf("FilesDownloaded: want 1, got %d", got)
	}
	if got := m.BytesDownloaded.Load(); got != 512 {
		t.Errorf("BytesDownloaded: want 512, got %d", got)
	}
	if got := m.FilesDeleted.Load(); got != 1 {
		t.Errorf("FilesDeleted: want 1, got %d", got)
	}
}

func TestMetrics_ActiveConnections(t *testing.T) {
	t.Parallel()
	ts, h := newTestServerWithMetrics(t)

	// 鍙戜竴涓姹傦紝metricsMiddleware 浼氬湪璇锋眰鏈熼棿浣?active +1锛岃姹傚悗褰?0
	resp, err := metricsHTTPClient().Get(ts.URL + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	resp.Body.Close()

	// 条件等待：连接关闭后 active 归 0（防 -race 调度延迟）。
	// 统一走 `testutil.WaitFor`（与全仓同一轮询实现；窗口按 race 构建放大）。
	testutil.WaitFor(t, testutil.ScaleTimeout(2*time.Second), func() bool {
		return h.metrics.ActiveConnections.Load() == 0
	}, "ActiveConnections 未归 0")
	if got := h.metrics.ActiveConnections.Load(); got != 0 {
		t.Errorf("ActiveConnections after request: want 0, got %d", got)
	}
}

func TestMetricsMiddleware_CountsRequests(t *testing.T) {
	t.Parallel()
	ts, h := newTestServerWithMetrics(t)

	for i := range 3 {
		resp, err := metricsHTTPClient().Get(ts.URL + "/metrics")
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		resp.Body.Close()
	}

	// 条件等待（防 -race 调度延迟致计数未落定）：计数达标即返回。
	testutil.WaitFor(t, testutil.ScaleTimeout(2*time.Second), func() bool {
		return h.metrics.RequestsTotal.Load() >= 3
	}, "RequestsTotal 未达 3")
	if got := h.metrics.RequestsTotal.Load(); got != 3 {
		t.Errorf("RequestsTotal: want 3, got %d", got)
	}
	if got := h.metrics.Requests2XX.Load(); got != 3 {
		t.Errorf("Requests2XX: want 3, got %d", got)
	}
}

func TestMetricsHandler_PrometheusFormat(t *testing.T) {
	t.Parallel()
	ts, h := newTestServerWithMetrics(t)
	h.metrics.RecordUpload(100)
	h.metrics.RecordDownload(200)
	h.metrics.RecordDelete()
	h.metrics.RecordKeyframeFragmented()

	resp, err := metricsHTTPClient().Get(ts.URL + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	text := string(body)

	checks := []string{
		"# TYPE sproxy_requests_total counter",
		"sproxy_bytes_uploaded 100",
		"sproxy_bytes_downloaded 200",
		"sproxy_files_deleted 1",
		"# TYPE sproxy_keyframe_fmp4_total counter",
		"sproxy_keyframe_fmp4_total 1",
		"# TYPE sproxy_active_connections gauge",
	}
	for _, c := range checks {
		if !strings.Contains(text, c) {
			t.Errorf("missing %q in metrics output:\n%s", c, text)
		}
	}
}

func TestMetricsSnapshot(t *testing.T) {
	t.Parallel()

	m := metrics.NewMetrics()
	m.RecordRequest(200)
	m.RecordRequest(404)
	m.RecordDownload(1024)
	m.RecordUpload(2048)
	m.RecordDelete()

	s := m.Snapshot()
	if s["requests_total"] != 2 {
		t.Errorf("requests_total = %d, want 2", s["requests_total"])
	}
	if s["requests_2xx"] != 1 {
		t.Errorf("requests_2xx = %d, want 1", s["requests_2xx"])
	}
	if s["requests_4xx"] != 1 {
		t.Errorf("requests_4xx = %d, want 1", s["requests_4xx"])
	}
	if s["bytes_uploaded"] != 2048 {
		t.Errorf("bytes_uploaded = %d, want 2048", s["bytes_uploaded"])
	}
	if s["bytes_downloaded"] != 1024 {
		t.Errorf("bytes_downloaded = %d, want 1024", s["bytes_downloaded"])
	}
	if s["files_deleted"] != 1 {
		t.Errorf("files_deleted = %d, want 1", s["files_deleted"])
	}
}

func TestMetricsSnapshot_Empty(t *testing.T) {
	t.Parallel()

	m := metrics.NewMetrics()
	s := m.Snapshot()
	if s["requests_total"] != 0 {
		t.Errorf("empty metrics: requests_total = %d, want 0", s["requests_total"])
	}
	if s["bytes_uploaded"] != 0 {
		t.Errorf("empty metrics: bytes_uploaded = %d, want 0", s["bytes_uploaded"])
	}
}

func TestMetricsSnapshot_Nil(t *testing.T) {
	t.Parallel()

	var m *metrics.Metrics
	s := m.Snapshot()
	if s != nil {
		t.Errorf("nil metrics: expected nil snapshot, got %v", s)
	}
}

func TestMetricsHandler_FullOutput(t *testing.T) {
	t.Parallel()
	ts, h := newTestServerWithMetrics(t)
	h.metrics.RequestsTotal.Add(10)
	h.metrics.Requests2XX.Add(5)
	h.metrics.Requests4XX.Add(3)
	h.metrics.Requests5XX.Add(1)
	h.metrics.BytesUploaded.Add(1000)
	h.metrics.BytesDownloaded.Add(500)
	h.metrics.ActiveConnections.Store(1) // middleware 浼氬湪璇锋眰鏈熼棿 +1锛屾渶缁堣緭鍑?2
	h.metrics.FilesUploaded.Add(3)
	h.metrics.FilesDownloaded.Add(2)
	h.metrics.FilesDeleted.Add(1)

	resp, err := metricsHTTPClient().Get(ts.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	output := string(body)

	checks := []string{
		"sproxy_requests_total 10",
		"sproxy_requests_2xx 5",
		"sproxy_requests_4xx 3",
		"sproxy_requests_5xx 1",
		"sproxy_bytes_uploaded 1000",
		"sproxy_bytes_downloaded 500",
		"sproxy_active_connections 2",
		"sproxy_files_uploaded 3",
		"sproxy_files_downloaded 2",
		"sproxy_files_deleted 1",
	}
	for _, c := range checks {
		if !strings.Contains(output, c) {
			t.Errorf("expected metrics output to contain %q", c)
		}
	}
	// 配额账本健康面（I3 接线钉住）：三个指标必须出现在 /metrics 输出——
	// 「降级/损坏/内存回退必须可观测」是配额功能硬要求，漏接线即静默放宽。
	// 值随进程级计数浮动，只断言指标名出现（不锁具体值）。
	for _, name := range []string{
		"sproxy_quota_ledger_corrupt_total",
		"sproxy_quota_ledger_degraded_total",
		"sproxy_quota_ledger_mem_fallback_total",
	} {
		if !strings.Contains(output, name) {
			t.Errorf("expected metrics output to contain %q", name)
		}
	}
}

func TestMetricsHandler_NilMetrics(t *testing.T) {
	t.Parallel()
	h := &Handlers{}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/metrics", nil)
	h.MetricsHandler(w, r)
	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "No metrics collected") {
		t.Errorf("expected 'No metrics collected' message")
	}
}

func TestMetricsHandler_WithMuxMetrics(t *testing.T) {
	t.Parallel()
	t.Skip("muxMetrics removed — aggregated from RouteTable now")
}
