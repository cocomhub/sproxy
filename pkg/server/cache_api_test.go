// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// cache_api_test.go 钉住「远程卷本地缓存池」的运维面（任务 17）：
//
//   - `GET /api/cache/pools` 暴露池/盘用量与条目数；
//   - `GET /api/cache/volumes/{name}` 暴露按状态分桶的条目统计与 awaiting_upload **原因分解**
//     （任务 14 审查 Ruling：运维出口必须能回答「为什么一直占着容量」）；
//   - `POST /api/cache/purge` 默认拒绝丢弃 awaiting_upload（409 + pending 数），force=true 才清；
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

	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/metrics"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// cacheAPIRoutes 只注册本任务的三条 handler（裸 mux，**不经过角色/包装器链**，聚焦响应
// 契约）。路由分类、双 mux 注册与 R35-b 审计登记由 R38/R35-b 门禁静态解析
// routes_files.go + TSV 兜底；本文件不重复验证包装器。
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
	pool := w.PoolByName(cacheWiringTestPool)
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
	if p.Used != 5 || p.Entries != 1 || p.AwaitingUpload != 0 {
		t.Fatalf("pool usage = %+v, want used=5 entries=1 awaiting_upload=0", p)
	}
	if len(p.Storages) != 1 || p.Storages[0].Used != 5 {
		t.Fatalf("storages = %+v, want single storage used=5", p.Storages)
	}
	if p.Storages[0].MaxBytes <= 0 || p.Capacity != p.Storages[0].MaxBytes {
		t.Fatalf("capacity = %d / storage max = %d", p.Capacity, p.Storages[0].MaxBytes)
	}
	if p.Storages[0].Root != "" {
		t.Fatalf("非 admin 不应看到盘根绝对路径：%q", p.Storages[0].Root)
	}

	// admin 可见盘根（排障需要物理落点）。
	rr = httptest.NewRecorder()
	req := httptest.NewRequestWithContext(settingsCtx("boss", string(accesskey.RoleAdmin)),
		http.MethodGet, "/api/cache/pools", nil)
	cacheAPIRoutes(h).ServeHTTP(rr, req)
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil || len(resp.Pools) != 1 {
		t.Fatalf("admin pools decode: %v body=%s", err, rr.Body.String())
	}
	if resp.Pools[0].Storages[0].Root == "" {
		t.Fatal("admin 应看到盘根绝对路径")
	}
}

// TestCacheVolumeAPI_ReportsAwaitingUploadReasons 锁定 awaiting_upload 条数与**可判定原因**分解。
func TestCacheVolumeAPI_ReportsAwaitingUploadReasons(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	pool := w.PoolByName(cacheWiringTestPool)
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/remote-existed.bin", Size: 3,
		State: cache.StateAwaitingUpload, RemoteExisted: true,
	})
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/rebuilt.bin", Size: 4,
		State: cache.StateAwaitingUpload, Rebuilt: true,
	})
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/no-hash.bin", Size: 5,
		State: cache.StateAwaitingUpload,
	})
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/pending.bin", Size: 6,
		State: cache.StateAwaitingUpload, LocalHash: "deadbeef",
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
	if v.States["awaiting_upload"].Entries != 4 || v.States["awaiting_upload"].Bytes != 18 {
		t.Fatalf("states = %+v", v.States)
	}
	want := map[string]int{
		string(cache.AwaitingUploadReasonRemoteExisted): 1,
		string(cache.AwaitingUploadReasonRebuilt):       1,
		string(cache.AwaitingUploadReasonMissingHash):   1,
		string(cache.AwaitingUploadReasonPendingUpload): 1,
	}
	if v.AwaitingUpload.Count != 4 || v.AwaitingUpload.Bytes != 18 {
		t.Fatalf("awaiting_upload = %+v, want count=4 bytes=18", v.AwaitingUpload)
	}
	for reason, n := range want {
		if v.AwaitingUpload.Reasons[reason] != n {
			t.Fatalf("reasons = %+v, want %s=%d", v.AwaitingUpload.Reasons, reason, n)
		}
	}
}

// TestCachePurge_RejectsWhenAwaitingUpload 锁定 Ruling：默认拒绝 + 409 含 pending 数，force 才清；
// removed/bytes/pending 必须来自**同一临界区快照**（Atomic PurgePrefix，不是预检估算）。
func TestCachePurge_RejectsWhenAwaitingUpload(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	pool := w.PoolByName(cacheWiringTestPool)
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/pending.bin", Size: 7,
		State: cache.StateAwaitingUpload, RemoteExisted: true,
	})
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/clean.bin", Size: 3, State: cache.StateClean,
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
	if got := len(pool.Entries()); got != 2 {
		t.Fatalf("拒绝清空不得删除任何条目：entries=%d, want 2", got)
	}

	rr = doSettingsReq(t, mux, context.Background(), http.MethodPost, "/api/cache/purge", []byte(`{"volume":"ext","force":true}`))
	if rr.Code != http.StatusOK {
		t.Fatalf("forced purge = %d body=%s", rr.Code, rr.Body.String())
	}
	var ok cachePurgeResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &ok); err != nil {
		t.Fatalf("decode ok: %v", err)
	}
	// removed/bytes/pending 均为同一次临界区统计：2 条（clean 3B + awaiting_upload 7B）、pending=1。
	if !ok.Success || ok.Removed != 2 || ok.Bytes != 10 || ok.Pending != 1 {
		t.Fatalf("forced purge body = %+v, want success removed=2 bytes=10 pending=1", ok)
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

// TestCachePurge_RequiresOwnerOrAdmin 锁定安全 C1：非卷归属者且非 admin 的 force 清空
// 必须 403 且**不删除** awaiting_upload 唯一副本；owner/admin 才允许。
func TestCachePurge_RequiresOwnerOrAdmin(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	pool := w.PoolByName(cacheWiringTestPool)
	commitAwaitingUpload := func() {
		commitCacheEntry(t, pool, cache.Entry{
			Volume: "ext", Path: "alice/user/secret.bin", Size: 11,
			State: cache.StateAwaitingUpload, RemoteExisted: true,
		})
	}
	commitAwaitingUpload()
	// 卷 ext 的 ACL 只放行 alice（模拟「用户自建卷」的归属边界）。
	vs := registry.NewSet([]volume.Volume{
		{Name: "main"},
		{Name: "ext", Type: "webdav", DirectLink: true,
			ACL: volume.ACL{Mode: volume.ModeAllow, Owners: map[string]struct{}{"alice": {}}}},
	}, map[string]*storage.Root{}, nil, nil, "main")
	t.Cleanup(func() { _ = vs.Close() })
	h := &Handlers{cacheWiring: w, logger: testLogger(), auditLogger: testLogger(), volSet: vs}
	mux := cacheAPIRoutes(h)
	body := []byte(`{"volume":"ext","force":true}`)

	rr := doSettingsReq(t, mux, settingsCtx("bob", string(accesskey.RoleUser)), http.MethodPost, "/api/cache/purge", body)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("非归属者 purge = %d body=%s, want 403", rr.Code, rr.Body.String())
	}
	if got := len(pool.Entries()); got != 1 {
		t.Fatalf("403 后 awaiting_upload 条目不得被删：entries=%d", got)
	}

	rr = doSettingsReq(t, mux, settingsCtx("alice", string(accesskey.RoleUser)), http.MethodPost, "/api/cache/purge", body)
	if rr.Code != http.StatusOK {
		t.Fatalf("owner purge = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := len(pool.Entries()); got != 0 {
		t.Fatalf("owner purge 后 entries=%d, want 0", got)
	}

	commitAwaitingUpload()
	rr = doSettingsReq(t, mux, settingsCtx("boss", string(accesskey.RoleAdmin)), http.MethodPost, "/api/cache/purge", body)
	if rr.Code != http.StatusOK {
		t.Fatalf("admin purge = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := len(pool.Entries()); got != 0 {
		t.Fatalf("admin purge 后 entries=%d, want 0", got)
	}
}

// TestCachePurge_PathPrefixIsObjectPrecise 锁定清空的前缀语义：`a` 不误伤 `a/b`。
func TestCachePurge_PathPrefixIsObjectPrecise(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	pool := w.PoolByName(cacheWiringTestPool)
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
	pool := w.PoolByName(cacheWiringTestPool)
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/c.bin", Size: 9, State: cache.StateClean,
	})
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/l.bin", Size: 4,
		State: cache.StateAwaitingUpload, RemoteExisted: true,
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
		`sproxy_remote_cache_awaiting_upload_entries{pool="pool1",volume="ext",reason="remote_existed"} 1`,
		`sproxy_remote_cache_storage_used_bytes{pool="pool1",storage="0"} 13`,
	} {
		if !strings.Contains(body, name) {
			t.Fatalf("/metrics 缺少 %q：\n%s", name, body)
		}
	}
	if strings.Contains(body, "sproxy_volume_cache_hits_total") {
		t.Fatal("未装配卷状态缓存时不应输出 sproxy_volume_cache_*（零回归）")
	}

	// 未装配任何缓存池 ⇒ 整段不输出（不伪造 0，M6 断言）。
	h2 := &Handlers{logger: testLogger(), auditLogger: testLogger(), metrics: metrics.NewMetrics()}
	rr = httptest.NewRecorder()
	h2.MetricsHandler(rr, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if strings.Contains(rr.Body.String(), "sproxy_remote_cache_") {
		t.Fatalf("未装配缓存池时不应输出 sproxy_remote_cache_*：\n%s", rr.Body.String())
	}
}

// TestCachePoolsAPI_ExposesHitRate 锁定池视图暴露 hits/misses（UI 据此渲染命中率；
// 此前 HTTP 面未提供 ⇒ UI 只能显示「—」，2026-12-01 补齐）。
func TestCachePoolsAPI_ExposesHitRate(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	pool := w.PoolByName(cacheWiringTestPool)
	// 用真实 CachedFS 造一次命中 + 一次未命中（计数只在 CachedFS 侧发生）。
	inner := &extFS{files: map[string]string{"alice/user/h.bin": "payload"}}
	cfs, err := cache.NewCachedFS(inner, pool, cache.FSOptions{Volume: "ext"})
	if err != nil {
		t.Fatalf("NewCachedFS: %v", err)
	}
	for i := range 2 {
		rc, oerr := cfs.OpenRead(t.Context(), "alice/user/h.bin")
		if oerr != nil {
			t.Fatalf("OpenRead(%d): %v", i, oerr)
		}
		_ = rc.Close()
	}
	want := pool.Stats()
	if want.Hits+want.Misses == 0 {
		t.Skip("夹具未产生命中/未命中计数（实现变化）")
	}
	h := newCacheOpsHandlers(t, w)
	rr := httptest.NewRecorder()
	cacheAPIRoutes(h).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/cache/pools", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/cache/pools = %d body=%s", rr.Code, rr.Body.String())
	}
	var resp cachePoolsResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil || len(resp.Pools) != 1 {
		t.Fatalf("decode: %v body=%s", err, rr.Body.String())
	}
	if resp.Pools[0].Hits != want.Hits || resp.Pools[0].Misses != want.Misses {
		t.Fatalf("API hits/misses = %d/%d, pool 统计 = %d/%d",
			resp.Pools[0].Hits, resp.Pools[0].Misses, want.Hits, want.Misses)
	}
}

// TestCachePoolsAPI_ExposesPoolConfig 锁定池列表回显**声明配置**（不只是用量）。
//
// 为什么需要（用户口径「优化 Web UI 缓存卷管理 / 跑通完整流程」）：UI 只能看到用量时，
// 无法回答「这个池的 default_action 是什么、有几条 policy、是 YAML 声明还是 UI 创建的、
// 重启后还在不在」。这些直接决定运维判断（尤其 `persisted`：UI 创建的池写覆盖文件、
// 重启自动恢复；YAML 声明的必须改配置文件）。
func TestCachePoolsAPI_ExposesPoolConfig(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, func(cfg *Config) {
		for i := range cfg.CachePools {
			if cfg.CachePools[i].Name != cacheWiringTestPool {
				continue
			}
			cfg.CachePools[i].DefaultAction = "nocache"
			cfg.CachePools[i].Watermark = 0.75
			cfg.CachePools[i].Policy = []config.CachePolicyConfig{{
				Match: "^s/", Action: "cache", Part: "window",
			}}
		}
		cfg.MarkUICachePool(cacheWiringTestPool, true)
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
		t.Fatalf("pools = %+v", resp.Pools)
	}
	cfgView := resp.Pools[0].Config
	if cfgView.DefaultAction != "nocache" {
		t.Fatalf("default_action = %q，want nocache", cfgView.DefaultAction)
	}
	if cfgView.PolicyRules != 1 || len(cfgView.PolicyMatch) != 1 || cfgView.PolicyMatch[0] != "^s/" {
		t.Fatalf("policy 回显 = %+v", cfgView)
	}
	if cfgView.Watermark != 0.75 {
		t.Fatalf("watermark = %v", cfgView.Watermark)
	}
	if cfgView.Persisted != "ui" {
		t.Fatalf("persisted = %q，want ui（UI 创建的池重启后自动恢复）", cfgView.Persisted)
	}
}

// TestCachePoolsAPI_ExposesUsingVolumes 锁定池列表回显「哪些卷在用这个池」。
//
// 为什么需要（缓存卷管理闭环）：删池守卫会因「仍被卷引用」返回 409，但 UI/CLI 在**删除之前**
// 看不到「谁在用」—— 运维只能改配置试错、或从 409 的错误文案里反推。把引用关系显式列出来，
// 「这个池能不能删 / 删了影响谁」就一眼可见（与 `poolUsers` 同一实现，不另算一套）。
func TestCachePoolsAPI_ExposesUsingVolumes(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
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
		t.Fatalf("pools = %+v", resp.Pools)
	}
	// 夹具里 ext 卷声明了本池 ⇒ 必须出现在 volumes 里（排序稳定）。
	if got := resp.Pools[0].Volumes; len(got) != 1 || got[0] != "ext" {
		t.Fatalf("volumes = %v，want [ext]（声明并已装饰）", got)
	}
}

// TestCachePoolsAPI_ReportsCanManage 锁定「能力位由服务端给出」。
//
// 缺陷面（UI 侧）：控制台「新建缓存池 / 删除」按钮此前对**所有登录用户**可见，但
// `POST|DELETE /api/cache/pools` 是 admin 专属 ⇒ 非 admin 完整填完表单后才被 403。
// UI 自己拿不到当前角色（前端没有 whoami 来源），所以能力位必须由服务端权威给出。
func TestCachePoolsAPI_ReportsCanManage(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	h := newCacheOpsHandlers(t, w)
	for _, tc := range []struct {
		role string
		want bool
	}{
		{string(accesskey.RoleAdmin), true},
		{string(accesskey.RoleUser), false},
		{string(accesskey.RoleReader), false},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/cache/pools", nil)
		req = req.WithContext(settingsCtx("boss", tc.role))
		rr := httptest.NewRecorder()
		cacheAPIRoutes(h).ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("role=%s GET = %d body=%s", tc.role, rr.Code, rr.Body.String())
		}
		var resp cachePoolsResponse
		if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp.CanManage != tc.want {
			t.Fatalf("role=%s can_manage = %v，want %v", tc.role, resp.CanManage, tc.want)
		}
	}
}

// TestCachePoolsAPI_ReportsDisabledPools 锁定「配置了但装配失败」的池在列表里可见并带原因。
//
// 缺陷面：`openCachePool` 重建失败时返回 `(nil, nil)`（fail-open，不阻断启动），但该池
// **既不在 `w.pools` 也不在任何响应里** ⇒ `GET /api/cache/pools` 完全看不到它。运维改了
// `cache_pools` 却发现「池不存在」，只能翻启动日志找原因（而日志可能早已轮转）。
func TestCachePoolsAPI_ReportsDisabledPools(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	// 模拟装配失败：登记禁用原因（生产由 openCachePool 在 Rebuild 失败时写入）。
	w.markPoolDisabled("broken-pool", "重建失败：状态库损坏")
	h := newCacheOpsHandlers(t, w)
	rr := httptest.NewRecorder()
	cacheAPIRoutes(h).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/cache/pools", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET = %d body=%s", rr.Code, rr.Body.String())
	}
	var resp cachePoolsResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v body=%s", err, rr.Body.String())
	}
	if len(resp.Disabled) != 1 {
		t.Fatalf("disabled = %+v，want 1 项", resp.Disabled)
	}
	if resp.Disabled[0].Name != "broken-pool" || !strings.Contains(resp.Disabled[0].Reason, "重建失败") {
		t.Fatalf("disabled 项 = %+v", resp.Disabled[0])
	}
}
