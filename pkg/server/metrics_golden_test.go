// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// metrics_golden_test.go 给 `/metrics` 输出加**顺序 + 名称 golden 断言**（2026-12，设计 §4.7）。
//
// 为什么需要：`MetricsHandler` 原来 190 行单函数，按子系统拆成 8 个 render helper。
// 拆分若改变**输出顺序或漏掉某组**，面板/告警不会报错，只会静默少数据——必须逐行锁住。
//
// 判据用「指标名序列」而不是全文：堆/运行时值（`sproxy_heap_alloc_bytes` 等）每次采样都变，
// 全文 golden 必然 flaky；名称序列能精确表达「输出结构与顺序」，且拆分前后**逐字节可比**
// （实测拆分前后仅两行 heap 值不同）。
//
// 变异验证：删掉任一 `h.render*Metrics(...)` 调用 ⇒ 该组指标名消失 ⇒ 红。

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// metricsGoldenOrder 是 `/metrics` 必须包含的指标名**出现顺序**（分组锚点）。
//
// 只列每组的代表名（完整 300+ 行没必要逐条钉）；顺序断言保证分组没被重排。
var metricsGoldenOrder = []string{
	"sproxy_requests_total",
	"sproxy_requests_2xx",
	"sproxy_requests_4xx",
	"sproxy_requests_5xx",
	"sproxy_request_duration_seconds",
	"sproxy_apdex",
	"sproxy_http_requests_total", // per-route（设计 §2.2）
	"sproxy_bytes_uploaded",
	"sproxy_bytes_downloaded",
	"sproxy_active_connections",
	"sproxy_files_uploaded",
	"sproxy_files_downloaded",
	"sproxy_files_deleted",
	"sproxy_audit_dropped_total",
	"sproxy_audit_evicted_total",
	"sproxy_audit_write_failed_total",
	"sproxy_audit_hook_panics_total",
	"sproxy_audit_rotate_total",
	"sproxy_cloud_task_failed_total",
	"sproxy_keyframe_fmp4_total",
	"sproxy_xfer_tcp_conns_opened_total",
	"sproxy_usage_upload_bytes_total",
	"sproxy_volume_io_total",
	"sproxy_range_intent_total",
	"sproxy_range_intent_requested_bytes_total",
	"sproxy_range_intent_skipped_total",
	"sproxy_quota_ledger_corrupt_total",
	"sproxy_backup_tasks_total",
	"sproxy_cloud_tasks_created",
}

// TestMetricsHandler_GoldenOrder 锁定分组顺序与「每组都真的被渲染」。
func TestMetricsHandler_GoldenOrder(t *testing.T) {
	t.Parallel()
	_, _, h := newTestServerWithAllRoutesAndHandlers(t, nil)
	if h.Metrics() == nil {
		t.Fatal("Metrics 未装配")
	}
	rec := httptest.NewRecorder()
	h.MetricsHandler(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	out := rec.Body.String()

	pos := 0
	for _, name := range metricsGoldenOrder {
		idx := strings.Index(out[pos:], name)
		if idx < 0 {
			t.Fatalf("指标 %q 在位置 %d 之后未出现（分组被删/被重排）", name, pos)
		}
		pos += idx
	}

	// 覆盖探针：两侧都要有足够体量，防「输出几乎为空也通过」。
	if lines := strings.Count(out, "\n"); lines < 200 {
		t.Fatalf("/metrics 只有 %d 行，远低于实际规模（拆分漏组？）", lines)
	}
}
