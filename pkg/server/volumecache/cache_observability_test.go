// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumecache

// cache_observability_test.go 锁定可观测性要求：Flush 次数/耗时、Snapshot 调用/耗时、
// evictTo 每轮耗时与条数、VerifyOnce 单轮时长都渲染进 `/metrics`（sproxy_remote_cache_*）
// 与 `/api/cache/pools`（ops 分区）。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/metrics"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// TestCachePoolsAPI_ExposesOpsObservability 锁定 ops 分区字段真实反映池状态库/轮次观测。
func TestCachePoolsAPI_ExposesOpsObservability(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	pool := w.PoolByName(cacheWiringTestPool)
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/a.bin", Size: 5, State: cache.StateClean,
	})
	if _, err := pool.EvictTo(0); err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	h := newCacheOpsHandlers(t, w)
	rr := httptest.NewRecorder()
	cacheAPIRoutes(h).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/cache/pools", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("pools = %d body=%s", rr.Code, rr.Body.String())
	}
	var resp cachePoolsResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil || len(resp.Pools) != 1 {
		t.Fatalf("decode: %v body=%s", err, rr.Body.String())
	}
	ops := resp.Pools[0].Ops
	if ops.EvictRounds < 1 || ops.EvictEntries != 1 {
		t.Fatalf("淘汰轮次/条数必须被观测：%+v", ops)
	}
	if ops.Flushes == 0 {
		t.Fatalf("状态库落盘次数必须被观测（Close/Commit 至少一次）：%+v", ops)
	}
	for _, field := range []string{"flushes", "access_flushes", "flush_nanos_total",
		"flush_nanos_max", "snapshot_calls", "snapshot_nanos_max", "evict_rounds",
		"evict_entries", "evict_nanos_max", "verify_rounds", "verify_nanos_max"} {
		if !strings.Contains(rr.Body.String(), `"`+field+`"`) {
			t.Fatalf("ops 分区缺少字段 %q：%s", field, rr.Body.String())
		}
	}
}

// TestMetricsHandler_RemoteCacheObservability 锁定 /metrics 暴露新观测指标名。
func TestMetricsHandler_RemoteCacheObservability(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	pool := w.PoolByName(cacheWiringTestPool)
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/a.bin", Size: 5, State: cache.StateClean,
	})
	if _, err := pool.EvictTo(0); err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	stat := func(context.Context, cache.EntryRef) (int64, int64, error) { return 5, 0, nil }
	if _, err := pool.VerifyOnce(t.Context(), 0, stat); err != nil {
		t.Fatalf("VerifyOnce: %v", err)
	}
	h := newCacheOpsHandlers(t, w)
	w.d.Metrics = metrics.NewMetrics
	rr := httptest.NewRecorder()
	h.MetricsHandler(rr, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rr.Body.String()
	for _, name := range []string{
		`sproxy_remote_cache_flushes_total{pool="pool1"}`,
		`sproxy_remote_cache_access_flushes_total{pool="pool1"}`,
		`sproxy_remote_cache_flush_max_nanos{pool="pool1"}`,
		`sproxy_remote_cache_snapshot_calls_total{pool="pool1"}`,
		`sproxy_remote_cache_snapshot_max_nanos{pool="pool1"}`,
		`sproxy_remote_cache_evict_rounds_total{pool="pool1"}`,
		`sproxy_remote_cache_evict_max_nanos{pool="pool1"}`,
		`sproxy_remote_cache_verify_rounds_total{pool="pool1"}`,
		`sproxy_remote_cache_verify_max_nanos{pool="pool1"}`,
		// P2-3：panic 与「容量不足」分开计数，运维据此区分扩盘与修 bug。
		`sproxy_remote_cache_degraded_total`,
		`sproxy_remote_cache_panic_recovered_total`,
	} {
		if !strings.Contains(body, name) {
			t.Fatalf("/metrics 缺少 %q：\n%s", name, body)
		}
	}
}
