// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// dup_report_api_metrics_test.go 锁住「扫描结果 → 指标」这条接线（变异「不记 ok」必须被
// 抓到；端到端黑盒读不到 Handlers 的 metrics 实例，故这里用同一 h 既发请求又读指标）。

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// TestDedupReport_ScanMetricsWiring 真实装配（h 由 RegisterRoutes 返回）⇒ POST scan ⇒
// 指标必须记 ok 且 gauge 更新。
func TestDedupReport_ScanMetricsWiring(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeDupReportFixture(t, root)
	h := newDupReportServerHandlers(t, root)

	req := httptest.NewRequest(http.MethodGet, "/api/dedup/report?mode=scan", nil)
	req = newDupReportAuthedRequest(req)
	rec := httptest.NewRecorder()
	h.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d，want 200，body=%s", rec.Code, rec.Body.String())
	}
	if !hasDedupScanResult(h.metrics.DedupScanSamples(), "ok") {
		t.Fatalf("成功扫描应记 result=ok，got %+v", h.metrics.DedupScanSamples())
	}
	if got := h.metrics.DedupDuplicateBytes(); got != 17 {
		t.Fatalf("gauge 应为 17（17B × (2-1)），got %d", got)
	}
}

// newDupReportServerHandlers 起一套真实装配并返回 *Handlers（供直接读 metrics）。
func newDupReportServerHandlers(t *testing.T, root string) *Handlers {
	t.Helper()
	cfg := Default()
	cfg.StorageRoot = root
	var cfgPtr atomic.Pointer[Config]
	cfgPtr.Store(cfg)
	noAuth := defaultNoAuthRegOpts()
	mux := http.NewServeMux()
	h := RegisterRoutes(t.Context(), RegisterRoutesOpts{
		Mux:                   mux,
		CfgPtr:                &cfgPtr,
		Version:               "test",
		BuildAt:               "test",
		Logger:                testLogger(),
		AuditLogger:           testLogger(),
		CredentialRing:        noAuth.CredentialRing,
		CredentialStore:       noAuth.CredentialStore,
		AllowInsecureLoopback: noAuth.AllowInsecureLoopback,
	})
	t.Cleanup(func() { _ = h.Close() })
	return h
}

// newDupReportAuthedRequest 因装配走 AllowInsecureLoopback（无认证兜底），请求无需凭据；
// 这里只把 RemoteAddr 设成回环以满足该模式的前置条件。
func newDupReportAuthedRequest(req *http.Request) *http.Request {
	req.RemoteAddr = "127.0.0.1:1234"
	return req
}
