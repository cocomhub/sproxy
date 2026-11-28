// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// cache_api_test.go 钉住「远程卷本地缓存池」的运维面（任务 17）：
//
//   - `GET /api/cache/pools` 暴露池/盘用量与条目数；
//   - `GET /api/cache/volumes/{name}` 暴露按状态分桶的条目统计与 local_only **原因分解**
//     （任务 14 审查 Ruling：运维出口必须能回答「为什么一直占着容量」）；
//   - `POST /api/cache/purge` 默认拒绝丢弃 local_only（409 + pending 数），force=true 才清；
//   - `/metrics` 的 `sproxy_remote_cache_*` 与既有 `sproxy_volume_cache_*` 不重名。
package server

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/metrics"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// cacheAPIRoutes 只注册本任务的三条 handler（不走角色门，聚焦响应契约；R38 数据表由
// archcheck 静态解析 routes_files.go）。
func cacheAPIRoutes(h *Handlers) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/cache/pools", h.cachePoolsHandler)
	mux.HandleFunc("GET /api/cache/volumes/{name}", h.cacheVolumeHandler)
	mux.HandleFunc("POST /api/cache/purge", h.cachePurgeHandler)
	return mux
}

// commitCacheEntry 直接向池状态库登记一条条目（不经写穿：本测试只关心运维读面）。
func commitCacheEntry(t *testing.T, pool *cache.Pool, e cache.Entry) {
	t.Helper()
	if e.Owner == "" {
		e.Owner = "alice"
	}
	if e.AccessAt == 0 {
		e.AccessAt = 1
	}
	if err := pool.Commit(e); err != nil {
		t.Fatalf("Commit(%+v): %v", e, err)
	}
}

// TestCachePoolsAPI_ReportsStorageUsage 锁定池/盘用量与条目数的对外形状。
func TestCachePoolsAPI_ReportsStorageUsage(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	pool := w.pool(cacheWiringTestPool)
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/a.bin", Size: 5, State: cache.StateClean,
	})
	h := newCacheOpsHandlers(t, w)
	rr := httptest.NewRecorder()
	cacheAPIRoutes(h).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/cache/pools", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/cache/pools = %d body=%s", rr.Code, rr.Body.String())
	}
	var resp cachePoolsResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v body=%s", err, rr.Body.String())
	}
	if len(resp.Pools) != 1 {
		t.Fatalf("pools = %+v, want 1", resp.Pools)
	}
	p := resp.Pools[0]
	if p.Name != cacheWiringTestPool {
		t.Fatalf("pool name = %q, want %q", p.Name, cacheWiringTestPool)
	}
	if p.Used != 5 || p.Entries != 1 || p.LocalOnly != 0 {
		t.Fatalf("pool usage = %+v, want used=5 entries=1 local_only=0", p)
	}
	if len(p.Storages) != 1 || p.Storages[0].Used != 5 {
		t.Fatalf("storages = %+v, want single storage used=5", p.Storages)
	}
	if p.Storages[0].MaxBytes <= 0 || p.Capacity != p.Storages[0].MaxBytes {
		t.Fatalf("capacity = %d / storage max = %d", p.Capacity, p.Storages[0].MaxBytes)
	}
}

// TestCacheVolumeAPI_ReportsLocalOnlyReasons 锁定 local_only 条数与**可判定原因**分解。
func TestCacheVolumeAPI_ReportsLocalOnlyReasons(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	pool := w.pool(cacheWiringTestPool)
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/remote-existed.bin", Size: 3,
		State: cache.StateLocalOnly, RemoteExisted: true,
	})
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/rebuilt.bin", Size: 4,
		State: cache.StateLocalOnly, Rebuilt: true,
	})
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/no-hash.bin", Size: 5,
		State: cache.StateLocalOnly,
	})
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/pending.bin", Size: 6,
		State: cache.StateLocalOnly, LocalHash: "deadbeef",
	})
	h := newCacheOpsHandlers(t, w)
	rr := httptest.NewRecorder()
	cacheAPIRoutes(h).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/cache/volumes/ext", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET volume = %d body=%s", rr.Code, rr.Body.String())
	}
	var v cacheVolumeView
	if err := json.Unmarshal(rr.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode: %v body=%s", err, rr.Body.String())
	}
	if v.Volume != "ext" || v.Pool != cacheWiringTestPool {
		t.Fatalf("volume view = %+v", v)
	}
	if v.Entries != 4 || v.Bytes != 18 {
		t.Fatalf("entries/bytes = %d/%d, want 4/18", v.Entries, v.Bytes)
	}
	if v.States["local_only"].Entries != 4 || v.States["local_only"].Bytes != 18 {
		t.Fatalf("states = %+v", v.States)
	}
	want := map[string]int{
		string(cache.LocalOnlyReasonRemoteExisted): 1,
		string(cache.LocalOnlyReasonRebuilt):       1,
		string(cache.LocalOnlyReasonMissingHash):   1,
		string(cache.LocalOnlyReasonPending):       1,
	}
	if v.LocalOnly.Count != 4 || v.LocalOnly.Bytes != 18 {
		t.Fatalf("local_only = %+v, want count=4 bytes=18", v.LocalOnly)
	}
	for reason, n := range want {
		if v.LocalOnly.Reasons[reason] != n {
			t.Fatalf("reasons = %+v, want %s=%d", v.LocalOnly.Reasons, reason, n)
		}
	}
}

// TestCachePurge_RejectsWhenLocalOnly 锁定 Ruling：默认拒绝 + 409 含 pending 数，force 才清。
func TestCachePurge_RejectsWhenLocalOnly(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	pool := w.pool(cacheWiringTestPool)
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/pending.bin", Size: 7,
		State: cache.StateLocalOnly, RemoteExisted: true,
	})
	h := newCacheOpsHandlers(t, w)
	var buf bytes.Buffer
	h.auditLogger = slog.New(slog.NewJSONHandler(&buf, nil))
	mux := cacheAPIRoutes(h)

	rr := doSettingsReq(t, mux, context.Background(), http.MethodPost, "/api/cache/purge", []byte(`{"volume":"ext"}`))
	if rr.Code != http.StatusConflict {
		t.Fatalf("purge without force = %d body=%s, want 409", rr.Code, rr.Body.String())
	}
	var deny cachePurgeResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &deny); err != nil {
		t.Fatalf("decode deny: %v", err)
	}
	if deny.Success || deny.Pending != 1 {
		t.Fatalf("409 body = %+v, want success=false pending=1", deny)
	}
	if got := len(pool.Entries()); got != 1 {
		t.Fatalf("local_only entry removed by rejected purge: entries=%d", got)
	}

	rr = doSettingsReq(t, mux, context.Background(), http.MethodPost, "/api/cache/purge", []byte(`{"volume":"ext","force":true}`))
	if rr.Code != http.StatusOK {
		t.Fatalf("forced purge = %d body=%s", rr.Code, rr.Body.String())
	}
	var ok cachePurgeResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &ok); err != nil {
		t.Fatalf("decode ok: %v", err)
	}
	if !ok.Success || ok.Removed != 1 || ok.Bytes != 7 {
		t.Fatalf("forced purge body = %+v, want success removed=1 bytes=7", ok)
	}
	if got := len(pool.Entries()); got != 0 {
		t.Fatalf("entries after forced purge = %d, want 0", got)
	}
	// R35-b 场景证据：成功与拒绝两条路径都留下 cache_purge 审计（const 引用亦为门禁证据）。
	if !strings.Contains(buf.String(), auditActionCachePurge) {
		t.Fatalf("审计未记录 %q：%s", auditActionCachePurge, buf.String())
	}
	if !strings.Contains(buf.String(), `"result":"denied"`) || !strings.Contains(buf.String(), `"result":"success"`) {
		t.Fatalf("审计缺少 denied/success 两条记录：%s", buf.String())
	}
}

// TestCachePurge_PathPrefixIsObjectPrecise 锁定清空的前缀语义：`a` 不误伤 `a/b`。
func TestCachePurge_PathPrefixIsObjectPrecise(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	pool := w.pool(cacheWiringTestPool)
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/a", Size: 1, State: cache.StateClean,
	})
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/a.bin", Size: 2, State: cache.StateClean,
	})
	h := newCacheOpsHandlers(t, w)
	rr := doSettingsReq(t, cacheAPIRoutes(h), context.Background(), http.MethodPost, "/api/cache/purge",
		[]byte(`{"volume":"ext","path":"alice/user/a"}`))
	if rr.Code != http.StatusOK {
		t.Fatalf("purge prefix = %d body=%s", rr.Code, rr.Body.String())
	}
	left := pool.Entries()
	if len(left) != 1 || left[0].Path != "alice/user/a.bin" {
		t.Fatalf("prefix purge 误伤同前缀其它对象：%+v", left)
	}
}

// TestCacheAPI_UnconfiguredIsExplicit 锁定未装配缓存时的显式语义（不伪造池、不 200 假成功）。
func TestCacheAPI_UnconfiguredIsExplicit(t *testing.T) {
	t.Parallel()
	h := &Handlers{logger: testLogger(), auditLogger: testLogger()}
	mux := cacheAPIRoutes(h)

	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/cache/pools", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("pools = %d", rr.Code)
	}
	var resp cachePoolsResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil || resp.Pools == nil || len(resp.Pools) != 0 {
		t.Fatalf("pools body = %s (err=%v), want empty array", rr.Body.String(), err)
	}

	rr = httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/cache/volumes/ext", nil))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("volume = %d, want 404", rr.Code)
	}

	rr = doSettingsReq(t, mux, context.Background(), http.MethodPost, "/api/cache/purge", []byte(`{"volume":"ext"}`))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("purge = %d, want 404", rr.Code)
	}
	rr = doSettingsReq(t, mux, context.Background(), http.MethodPost, "/api/cache/purge", []byte(`{}`))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("purge without volume = %d, want 400", rr.Code)
	}
}

// TestMetricsHandler_RemoteCacheMetrics 锁定指标名不与既有 `sproxy_volume_cache_*` 冲突。
func TestMetricsHandler_RemoteCacheMetrics(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	pool := w.pool(cacheWiringTestPool)
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/c.bin", Size: 9, State: cache.StateClean,
	})
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/l.bin", Size: 4,
		State: cache.StateLocalOnly, RemoteExisted: true,
	})
	h := newCacheOpsHandlers(t, w)
	h.metrics = metrics.NewMetrics()

	rr := httptest.NewRecorder()
	h.MetricsHandler(rr, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rr.Body.String()
	for _, name := range []string{
		"sproxy_remote_cache_hits_total",
		"sproxy_remote_cache_misses_total",
		"sproxy_remote_cache_verify_mismatch_total",
		"sproxy_remote_cache_evicted_entries_total",
		"sproxy_remote_cache_hit_latency_seconds",
		`sproxy_remote_cache_entries{pool="pool1",volume="ext",state="clean"} 1`,
		`sproxy_remote_cache_local_only_entries{pool="pool1",volume="ext",reason="remote_existed"} 1`,
		`sproxy_remote_cache_storage_used_bytes{pool="pool1",storage="0"} 13`,
	} {
		if !strings.Contains(body, name) {
			t.Fatalf("/metrics 缺少 %q：\n%s", name, body)
		}
	}
	if strings.Contains(body, "sproxy_volume_cache_hits_total") {
		t.Fatal("未装配卷状态缓存时不应输出 sproxy_volume_cache_*（零回归）")
	}
}
