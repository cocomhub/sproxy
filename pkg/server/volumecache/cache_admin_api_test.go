// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumecache

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// cacheAdminRoutes 注册缓存池运维面的五条 handler（裸 mux，聚焦响应契约；
// 路由分类/审计登记由 R38/R35-b 门禁静态解析 routes_files.go + TSV 兜底）。
func cacheAdminRoutes(h *Service) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/cache/pools", h.CachePoolsCreateHandler)
	mux.HandleFunc("DELETE /api/cache/pools/{name}", h.CachePoolsDeleteHandler)
	mux.HandleFunc("GET /api/cache/pools/{name}/entries", h.CachePoolEntriesHandler)
	mux.HandleFunc("GET /api/cache/pools/{name}/entry", h.CachePoolEntryContentHandler)
	mux.HandleFunc("DELETE /api/cache/pools/{name}/entry", h.CachePoolEntryDeleteHandler)
	return mux
}

// cacheAdminReq 构造带角色上下文的请求。
func cacheAdminReq(t *testing.T, role, method, target string, body string) *http.Request {
	t.Helper()
	var r *http.Request
	if body == "" {
		r = httptest.NewRequestWithContext(settingsCtx("boss", role), method, target, nil)
	} else {
		r = httptest.NewRequestWithContext(settingsCtx("boss", role), method, target, strings.NewReader(body))
	}
	r.Header.Set("Content-Type", "application/json")
	return r
}

// createUICachePool 经 handler 创建 UI 池并返回池名。
func createUICachePool(t *testing.T, h *Service, name, diskPath string) {
	t.Helper()
	body, err := json.Marshal(cachePoolCreateRequest{
		Name:     name,
		Storages: []cacheStorageRequest{{Path: diskPath, MaxBytes: 1 << 20}},
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	rr := httptest.NewRecorder()
	cacheAdminRoutes(h).ServeHTTP(rr, cacheAdminReq(t, string(accesskey.RoleAdmin), http.MethodPost, "/api/cache/pools", string(body)))
	if rr.Code != http.StatusOK {
		t.Fatalf("POST /api/cache/pools = %d body=%s", rr.Code, rr.Body.String())
	}
}

// TestCachePoolsCreateAPI_PersistsAndOpens 锁定创建闭环：配置校验 → 覆盖文件落盘 → 运行期打开。
func TestCachePoolsCreateAPI_PersistsAndOpens(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	h := newCacheOpsHandlers(t, w)
	disk := t.TempDir()
	var buf bytes.Buffer
	w.d.EmitEvent = testAuditRecorder(slog.New(slog.NewJSONHandler(&buf, nil)))
	createUICachePool(t, h, "ui-pool", disk)
	if !strings.Contains(buf.String(), "cache_pool_create") {
		t.Fatalf("缺少 cache_pool_create 审计：%s", buf.String())
	}

	if w.PoolByName("ui-pool") == nil {
		t.Fatal("运行期应已打开 ui-pool")
	}
	if !w.cfg.UICachePool("ui-pool") {
		t.Fatal("应标记 UI 归属")
	}
	overlay := config.CachePoolsOverlayPath(w.cfg.StorageRoot)
	pools, err := config.LoadCachePoolsOverlay(overlay)
	if err != nil || len(pools) != 1 || pools[0].Name != "ui-pool" {
		t.Fatalf("覆盖文件 = %+v/%v, want ui-pool", pools, err)
	}
	// 重复创建 ⇒ 409；非 admin ⇒ 403。
	bodyBytes, _ := json.Marshal(cachePoolCreateRequest{
		Name:     "ui-pool",
		Storages: []cacheStorageRequest{{Path: disk, MaxBytes: 1 << 20}},
	})
	body := string(bodyBytes)
	rr := httptest.NewRecorder()
	cacheAdminRoutes(h).ServeHTTP(rr, cacheAdminReq(t, string(accesskey.RoleAdmin), http.MethodPost, "/api/cache/pools", body))
	if rr.Code != http.StatusConflict {
		t.Fatalf("重复创建 = %d, want 409 body=%s", rr.Code, rr.Body.String())
	}
	rr = httptest.NewRecorder()
	cacheAdminRoutes(h).ServeHTTP(rr, cacheAdminReq(t, string(accesskey.RoleUser), http.MethodPost, "/api/cache/pools", body))
	if rr.Code != http.StatusForbidden {
		t.Fatalf("非 admin 创建 = %d, want 403", rr.Code)
	}
	// 缺存储目录 ⇒ 400。
	rr = httptest.NewRecorder()
	cacheAdminRoutes(h).ServeHTTP(rr, cacheAdminReq(t, string(accesskey.RoleAdmin), http.MethodPost, "/api/cache/pools", `{"name":"empty"}`))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("缺 storages = %d, want 400", rr.Code)
	}
}

// TestCachePoolsCreateAPI_FirstPoolWithZeroConfiguredPools 锁定「启动时零池也能从 Web UI/API
// 建第一个池」（2026-12-14 空配置实测）：此前 Build 在 `len(cfg.CachePools)==0` 时提前
// return，`storeDir` 恒空 ⇒ CreatePoolRuntime 恒报「缓存状态库目录未初始化」⇒ 新部署的
// 缓存能力无法自举（API 提供创建入口，但永远失败）。
func TestCachePoolsCreateAPI_FirstPoolWithZeroConfiguredPools(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *config.Config) { cfg.CachePools = nil })
	if w.storeDir == "" {
		t.Fatal("零池装配也必须初始化缓存状态库目录（否则运行期建池不可用）")
	}
	h := newCacheOpsHandlers(t, w)
	createUICachePool(t, h, "first-pool", t.TempDir())
	if w.PoolByName("first-pool") == nil {
		t.Fatal("零池部署下创建的第一个池应成功打开")
	}
}

// TestCachePoolsCreateAPI_ReportsRootCauseOnOpenFailure 锁定失败可观测性：池打不开时
// ① 原始原因进日志（运维能定位）② admin-only 响应体带原因（用户不用猜）。
// 此前两者都只有脱敏类别 error=failed，部署实测完全无法定位（真因：storeDir 未初始化）。
func TestCachePoolsCreateAPI_ReportsRootCauseOnOpenFailure(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *config.Config) { cfg.CachePools = nil })
	var buf bytes.Buffer
	w.log = slog.New(slog.NewTextHandler(&buf, nil))
	// 人为破坏状态库目录：运行期建池必然失败。
	w.storeDir = ""
	h := newCacheOpsHandlers(t, w)
	body, err := json.Marshal(cachePoolCreateRequest{
		Name:     "broken-pool",
		Storages: []cacheStorageRequest{{Path: t.TempDir(), MaxBytes: 1 << 20}},
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	rr := httptest.NewRecorder()
	cacheAdminRoutes(h).ServeHTTP(rr, cacheAdminReq(t, string(accesskey.RoleAdmin), http.MethodPost, "/api/cache/pools", string(body)))
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("创建失败 = %d, want 500 body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "缓存状态库目录未初始化") {
		t.Fatalf("响应体应带根因（否则用户无法定位）：%s", rr.Body.String())
	}
	if !strings.Contains(buf.String(), "缓存状态库目录未初始化") {
		t.Fatalf("日志应带根因（否则运维无法定位）：%s", buf.String())
	}
}

// TestCachePoolsDeleteAPI_GuardsAndPurge 锁定删除守卫（YAML 池拒绝 / awaiting_upload 需 force）
// 与成功删除后「运行期移除 + 覆盖文件收缩 + 物理条目清空」。
func TestCachePoolsDeleteAPI_GuardsAndPurge(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	h := newCacheOpsHandlers(t, w)
	// ① 配置文件声明的池不允许经 API 删除（只能改配置）。
	rr := httptest.NewRecorder()
	cacheAdminRoutes(h).ServeHTTP(rr, cacheAdminReq(t, string(accesskey.RoleAdmin), http.MethodDelete,
		"/api/cache/pools/"+cacheWiringTestPool, ""))
	if rr.Code != http.StatusForbidden {
		t.Fatalf("删除 YAML 池 = %d, want 403", rr.Code)
	}
	// ② UI 池：awaiting_upload 未 force ⇒ 409；force ⇒ 200 且条目/池/覆盖文件全部收敛。
	var buf bytes.Buffer
	w.d.EmitEvent = testAuditRecorder(slog.New(slog.NewJSONHandler(&buf, nil)))
	createUICachePool(t, h, "ui-del", t.TempDir())
	pool := w.PoolByName("ui-del")
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/only.bin", Size: 3, State: cache.StateAwaitingUpload,
	})
	rr = httptest.NewRecorder()
	cacheAdminRoutes(h).ServeHTTP(rr, cacheAdminReq(t, string(accesskey.RoleAdmin), http.MethodDelete,
		"/api/cache/pools/ui-del", ""))
	if rr.Code != http.StatusConflict {
		t.Fatalf("含 awaiting_upload 删除 = %d, want 409 body=%s", rr.Code, rr.Body.String())
	}
	if w.PoolByName("ui-del") == nil {
		t.Fatal("拒绝后池必须保留")
	}
	rr = httptest.NewRecorder()
	cacheAdminRoutes(h).ServeHTTP(rr, cacheAdminReq(t, string(accesskey.RoleAdmin), http.MethodDelete,
		"/api/cache/pools/ui-del?force=true", ""))
	if rr.Code != http.StatusOK {
		t.Fatalf("force 删除 = %d body=%s", rr.Code, rr.Body.String())
	}
	if w.PoolByName("ui-del") != nil {
		t.Fatal("删除后运行期不得再有该池")
	}
	if !strings.Contains(buf.String(), "cache_pool_delete") {
		t.Fatalf("缺少 cache_pool_delete 审计：%s", buf.String())
	}
	if w.cfg.UICachePool("ui-del") {
		t.Fatal("删除后不得保留 UI 归属")
	}
	pools, err := config.LoadCachePoolsOverlay(config.CachePoolsOverlayPath(w.cfg.StorageRoot))
	if err != nil || len(pools) != 0 {
		t.Fatalf("覆盖文件应收缩为空: %+v/%v", pools, err)
	}
}

// TestCachePoolEntriesAPI_FilterAndPaginate 锁定条目列举的过滤与分页。
func TestCachePoolEntriesAPI_FilterAndPaginate(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	pool := w.PoolByName(cacheWiringTestPool)
	commitCacheEntry(t, pool, cache.Entry{Volume: "ext", Path: "alice/user/b.bin", Size: 2, State: cache.StateClean})
	commitCacheEntry(t, pool, cache.Entry{Volume: "ext", Path: "alice/user/a.bin", Size: 1, State: cache.StateClean})
	commitCacheEntry(t, pool, cache.Entry{Volume: "other", Path: "alice/user/c.bin", Size: 3, State: cache.StateAwaitingUpload})
	h := newCacheOpsHandlers(t, w)

	get := func(target string) cacheEntriesResponse {
		t.Helper()
		rr := httptest.NewRecorder()
		cacheAdminRoutes(h).ServeHTTP(rr, cacheAdminReq(t, string(accesskey.RoleAdmin), http.MethodGet, target, ""))
		if rr.Code != http.StatusOK {
			t.Fatalf("GET %s = %d body=%s", target, rr.Code, rr.Body.String())
		}
		var resp cacheEntriesResponse
		if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return resp
	}
	base := "/api/cache/pools/" + cacheWiringTestPool + "/entries"
	all := get(base)
	if all.Total != 3 || len(all.Entries) != 3 {
		t.Fatalf("all = %+v, want 3 条", all)
	}
	if all.Entries[0].Path != "alice/user/a.bin" || all.Entries[1].Path != "alice/user/b.bin" {
		t.Fatalf("应按 volume,path 排序: %+v", all.Entries)
	}
	if got := get(base + "?volume=other"); got.Total != 1 || got.Entries[0].State != "awaiting_upload" {
		t.Fatalf("volume 过滤 = %+v", got)
	}
	if got := get(base + "?state=clean"); got.Total != 2 {
		t.Fatalf("state 过滤 = %+v", got)
	}
	if got := get(base + "?prefix=alice/user/b"); got.Total != 1 {
		t.Fatalf("prefix 过滤 = %+v", got)
	}
	paged := get(base + "?limit=1&offset=1")
	if paged.Total != 3 || len(paged.Entries) != 1 || paged.Entries[0].Path != "alice/user/b.bin" {
		t.Fatalf("分页 = %+v", paged)
	}
}

// TestCachePoolEntryContentAPI_HexAndASCII 锁定内容片段：hex/ASCII 双视图、range 裁剪、越界 EOF、
// 缺失 404、非法参数 400。
func TestCachePoolEntryContentAPI_HexAndASCII(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	pool := w.PoolByName(cacheWiringTestPool)
	commitCacheEntry(t, pool, cache.Entry{Volume: "ext", Path: "alice/user/x.bin", Size: 10, State: cache.StateClean})
	// 写入真实物理内容（Commit 只登记状态；内容读取走物理文件）。
	ref := cache.EntryRef{Owner: "alice", Volume: "ext", Path: "alice/user/x.bin"}
	writeCacheEntryBytes(t, pool, ref, []byte("ab\x00cd123456"))
	h := newCacheOpsHandlers(t, w)

	get := func(target string) (*httptest.ResponseRecorder, cacheEntryContentResponse) {
		t.Helper()
		rr := httptest.NewRecorder()
		cacheAdminRoutes(h).ServeHTTP(rr, cacheAdminReq(t, string(accesskey.RoleAdmin), http.MethodGet, target, ""))
		var resp cacheEntryContentResponse
		if rr.Code == http.StatusOK {
			if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
				t.Fatalf("decode: %v body=%s", err, rr.Body.String())
			}
		}
		return rr, resp
	}
	base := "/api/cache/pools/" + cacheWiringTestPool + "/entry?volume=ext&path=alice/user/x.bin"
	rr, resp := get(base + "&offset=1&length=3")
	if rr.Code != http.StatusOK {
		t.Fatalf("content = %d body=%s", rr.Code, rr.Body.String())
	}
	if resp.Hex != "620063" || resp.ASCII != "b.c" || resp.Size != 11 || resp.Length != 3 {
		t.Fatalf("content = %+v, want hex=620063 ascii=b.c size=12", resp)
	}
	// 长度裁剪到剩余字节。
	if _, resp = get(base + "&offset=9&length=64"); resp.Length != 2 || resp.ASCII != "56" {
		t.Fatalf("clamp = %+v, want 2 字节", resp)
	}
	// offset 越界 ⇒ 200 + 0 字节（io.EOF 不算失败）。
	if rr, resp = get(base + "&offset=99&length=8"); rr.Code != http.StatusOK || resp.Length != 0 {
		t.Fatalf("越界 = %d %+v", rr.Code, resp)
	}
	// 缺失条目 404；非法 range 400；缺参数 400。
	if rr, _ = get("/api/cache/pools/" + cacheWiringTestPool + "/entry?volume=ext&path=alice/user/none"); rr.Code != http.StatusNotFound {
		t.Fatalf("缺失 = %d, want 404", rr.Code)
	}
	if rr, _ = get(base + "&length=-1"); rr.Code != http.StatusBadRequest {
		t.Fatalf("非法 length = %d, want 400", rr.Code)
	}
	if rr, _ = get("/api/cache/pools/" + cacheWiringTestPool + "/entry?volume=ext"); rr.Code != http.StatusBadRequest {
		t.Fatalf("缺 path = %d, want 400", rr.Code)
	}
}

// TestCachePoolEntryDeleteAPI_AwaitingUploadGuardAndAudit 锁定单条删除的守卫与审计动作
// （R35-b 场景证据：cache_entry_delete）。
func TestCachePoolEntryDeleteAPI_AwaitingUploadGuardAndAudit(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	pool := w.PoolByName(cacheWiringTestPool)
	commitCacheEntry(t, pool, cache.Entry{Volume: "ext", Path: "alice/user/lo.bin", Size: 3, State: cache.StateAwaitingUpload})
	commitCacheEntry(t, pool, cache.Entry{Volume: "ext", Path: "alice/user/ok.bin", Size: 3, State: cache.StateClean})
	h := newCacheOpsHandlers(t, w)
	var buf bytes.Buffer
	w.d.EmitEvent = testAuditRecorder(slog.New(slog.NewJSONHandler(&buf, nil)))

	base := "/api/cache/pools/" + cacheWiringTestPool + "/entry?volume=ext"
	rr := httptest.NewRecorder()
	cacheAdminRoutes(h).ServeHTTP(rr, cacheAdminReq(t, string(accesskey.RoleAdmin), http.MethodDelete, base+"&path=alice/user/lo.bin", ""))
	if rr.Code != http.StatusConflict {
		t.Fatalf("awaiting_upload 删除 = %d, want 409", rr.Code)
	}
	rr = httptest.NewRecorder()
	cacheAdminRoutes(h).ServeHTTP(rr, cacheAdminReq(t, string(accesskey.RoleAdmin), http.MethodDelete, base+"&path=alice/user/ok.bin", ""))
	if rr.Code != http.StatusOK {
		t.Fatalf("clean 删除 = %d body=%s", rr.Code, rr.Body.String())
	}
	if _, ok := pool.Entry(cache.EntryRef{Owner: "alice", Volume: "ext", Path: "alice/user/ok.bin"}); ok {
		t.Fatal("删除后条目应消失")
	}
	// R35-b 场景证据：cache_entry_delete 必须出现在审计输出（成功与拒绝两态）。
	if !strings.Contains(buf.String(), "cache_entry_delete") {
		t.Fatalf("缺少 cache_entry_delete 审计：%s", buf.String())
	}
	if !strings.Contains(buf.String(), `"result":"denied"`) || !strings.Contains(buf.String(), `"result":"success"`) {
		t.Fatalf("审计缺少 denied/success：%s", buf.String())
	}
}

// writeCacheEntryBytes 经写事务写入物理内容（内容读取需要真实文件）。
func writeCacheEntryBytes(t *testing.T, pool *cache.Pool, ref cache.EntryRef, data []byte) {
	t.Helper()
	h, err := pool.BeginWrite(ref, int64(len(data)))
	if err != nil {
		t.Fatalf("BeginWrite: %v", err)
	}
	t.Cleanup(h.Abort)
	if _, err := h.Write(data); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := h.Commit(int64(len(data)), cache.StateClean); err != nil {
		t.Fatalf("Commit: %v", err)
	}
}

// TestCachePoolEntriesAPI_ExposesWindowRange 锁定窗口条目的**区间**必须暴露。
//
// 回归背景（2026-12-02 生产实测）：同一密文 blob 有多个 4 MiB 窗口条目，API 只给
// `window_part=true` ⇒ CLI/UI 里几条看起来完全一样，无法判断是否重复/错位。
func TestCachePoolEntriesAPI_ExposesWindowRange(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	pool := w.PoolByName(cacheWiringTestPool)
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/w.bin", Size: 16 << 20, State: cache.StateClean,
		Part: &cache.Part{Window: 3, Off: 12 << 20, End: 16 << 20},
	})
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/whole.bin", Size: 1024, State: cache.StateClean,
	})
	h := newCacheOpsHandlers(t, w)
	rr := httptest.NewRecorder()
	cacheAdminRoutes(h).ServeHTTP(rr, cacheAdminReq(t, string(accesskey.RoleAdmin), http.MethodGet,
		"/api/cache/pools/"+cacheWiringTestPool+"/entries", ""))
	if rr.Code != http.StatusOK {
		t.Fatalf("entries = %d body=%s", rr.Code, rr.Body.String())
	}
	var resp cacheEntriesResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	byPath := map[string]cacheEntryView{}
	for _, e := range resp.Entries {
		byPath[e.Path] = e
	}
	win := byPath["alice/user/w.bin"]
	if !win.WindowPart || win.Window == nil || *win.Window != 3 ||
		win.PartOff == nil || *win.PartOff != 12<<20 || win.PartEnd == nil || *win.PartEnd != 16<<20 {
		t.Fatalf("窗口条目应暴露 window/part_off/part_end：%+v", win)
	}
	whole := byPath["alice/user/whole.bin"]
	if whole.WindowPart || whole.Window != nil || whole.PartOff != nil || whole.PartEnd != nil {
		t.Fatalf("整块条目不应带窗口字段：%+v", whole)
	}
}

// TestCachePoolEntriesAPI_DoesNotTakeFullSnapshot 锁定条目列举/单条目定位**不再取全表快照**。
//
// `filterCacheEntries`（条目浏览器）与 `lookupCacheEntryRef`（按 volume+path 定位）都只需要
// 「遍历一遍 + 自己排序」，却调用了 `pool.Entries()` ⇒ `Store.Snapshot()`（读锁内构造全部键 +
// 排序，O(n log n)）。大池上一次列举/一次删除请求的定位就会长时间占住状态库读锁。
//
// 判据用**行为**（snapshot_calls 指标不增长），换实现也有效。
func TestCachePoolEntriesAPI_DoesNotTakeFullSnapshot(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	pool := w.PoolByName(cacheWiringTestPool)
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/a.bin", Size: 10, State: cache.StateClean,
	})
	h := newCacheOpsHandlers(t, w)
	before := pool.Stats().SnapshotCalls

	rr := httptest.NewRecorder()
	cacheAdminRoutes(h).ServeHTTP(rr, cacheAdminReq(t, string(accesskey.RoleAdmin), http.MethodGet,
		"/api/cache/pools/"+cacheWiringTestPool+"/entries", ""))
	if rr.Code != http.StatusOK {
		t.Fatalf("entries = %d body=%s", rr.Code, rr.Body.String())
	}
	if after := pool.Stats().SnapshotCalls; after != before {
		t.Fatalf("条目列举不得调用全表快照：snapshot_calls %d → %d", before, after)
	}
}

// TestCacheEntriesAPI_RejectsUnknownState 锁定「非法 state 必须 400，不得静默返回 0 条」。
//
// 真实缺陷（2026-12-04 生产实测）：`sclient cache entries <pool> --state bogus` 返回
// `total=0`，与「确实没有该状态的条目」**完全同形** ⇒ 运维会误判「缓存是空的/状态写错了」
// 而实际是参数拼错。state 是**闭集**（awaiting_upload/unverified/clean），非法值必须显式拒绝。
func TestCacheEntriesAPI_RejectsUnknownState(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	h := newCacheOpsHandlers(t, w)
	rr := httptest.NewRecorder()
	cacheAdminRoutes(h).ServeHTTP(rr,
		cacheAdminReq(t, string(accesskey.RoleAdmin), http.MethodGet,
			"/api/cache/pools/"+cacheWiringTestPool+"/entries?state=bogus", ""))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("非法 state = %d，want 400（静默 0 条会与「真没有」混淆）body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "awaiting_upload") {
		t.Fatalf("400 响应应列出合法值，实际 %s", rr.Body.String())
	}
	// 合法值照常工作。
	for _, st := range []string{"", "clean", "awaiting_upload", "unverified"} {
		rr2 := httptest.NewRecorder()
		cacheAdminRoutes(h).ServeHTTP(rr2,
			cacheAdminReq(t, string(accesskey.RoleAdmin), http.MethodGet,
				"/api/cache/pools/"+cacheWiringTestPool+"/entries?state="+st, ""))
		if rr2.Code != http.StatusOK {
			t.Fatalf("state=%q = %d，want 200 body=%s", st, rr2.Code, rr2.Body.String())
		}
	}
}

// TestDeletePoolRuntime_RemovesAllStateFiles 锁定「删池带走该池的**全部**状态产物」。
//
// 真实缺陷（2026-12-04 生产实测）：`teardownPool` 只删 `<pool>.json`，留下
// `<pool>.d/`、`<pool>.awaiting_upload.json`、`<pool>.access.json`。生产取证：删除 `probe-cli`
// 池后 `<meta/cache>/probe-cli.awaiting_upload.json` 仍在。
//
// 后果不只是磁盘泄漏 —— **重建同名池**时会读到旧 `awaiting_upload.json`，把早已不存在的
// 文件当成「待补传唯一副本」⇒ 删除守卫永久 409、待补传计数虚高。
func TestDeletePoolRuntime_RemovesAllStateFiles(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *config.Config) {
		cfg.MarkUICachePool(cacheWiringTestPool, true)
	})
	storeDir := w.storeDir
	base := filepath.Join(storeDir, cacheWiringTestPool)

	// 造齐四类产物（模拟一次真实落盘后的形态）。
	artifacts := []string{
		base + ".json",
		filepath.Join(storeDir, cacheWiringTestPool+".d", "0.json"),
		base + ".awaiting_upload.json",
		base + ".access.json",
	}
	for _, f := range artifacts {
		if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(f, []byte("{}"), 0o600); err != nil {
			t.Fatalf("WriteFile(%s): %v", f, err)
		}
	}
	sibling := filepath.Join(storeDir, cacheWiringTestPool+"x.json")
	if err := os.WriteFile(sibling, []byte("{}"), 0o600); err != nil {
		t.Fatalf("WriteFile sibling: %v", err)
	}

	if err := w.DeletePoolRuntime(cacheWiringTestPool, false); err != nil {
		t.Fatalf("DeletePoolRuntime: %v", err)
	}
	for _, f := range artifacts {
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Fatalf("删除池后仍有残留：%s（err=%v）", f, err)
		}
	}
	if _, err := os.Stat(sibling); err != nil {
		t.Fatalf("兄弟池文件不得被删：%v", err)
	}
}

// TestDeletePoolRuntime_BatchesPurgePerVolume 锁定「删池不按条目逐个落盘」。
//
// 背景：`purgePoolEntries` 逐条 `pool.DeleteEntry(...)`，而每次 `DeleteEntry` 都会
// `store.Flush()`（fsync）。10 万条目的池 ⇒ 10 万次 fsync（几十秒到分钟级），且中途失败会
// 留下「删了一半」的池。
//
// `PurgePrefix(volume, "", force)` 在**单个临界区**完成「统计 + 守卫 + 摘除」，末尾只落盘一次
// ⇒ 删池的落盘次数从 O(条目数) 降到 O(卷数)。
func TestDeletePoolRuntime_BatchesPurgePerVolume(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *config.Config) {
		cfg.MarkUICachePool(cacheWiringTestPool, true)
	})
	pool := w.PoolByName(cacheWiringTestPool)
	for _, vol := range []string{"ext", "ext2"} {
		for i := range 5 {
			commitCacheEntry(t, pool, cache.Entry{
				Volume: vol, Path: "alice/user/f" + string(rune('a'+i)), Size: 4, State: cache.StateClean,
			})
		}
	}
	before := pool.Stats().Flushes
	if err := w.DeletePoolRuntime(cacheWiringTestPool, false); err != nil {
		t.Fatalf("DeletePoolRuntime: %v", err)
	}
	delta := pool.Stats().Flushes - before
	if delta > 5 {
		t.Fatalf("删池落盘次数 = %d，按条目逐条落盘（条目 10）；应按卷批量（≤5）", delta)
	}
}

// TestDeletePoolRuntime_PurgeBatchCoversAllVolumes 锁定批量清空**覆盖全部卷**（不只看落盘次数）。
//
// 批量化的风险是「漏卷」：只清第一个卷就返回 ⇒ 池删掉了但另一个卷的条目还在（泄漏）。
func TestDeletePoolRuntime_PurgeBatchCoversAllVolumes(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *config.Config) {
		cfg.MarkUICachePool(cacheWiringTestPool, true)
	})
	pool := w.PoolByName(cacheWiringTestPool)
	vols := []string{"ext", "ext2", "ext3"}
	for _, vol := range vols {
		for i := range 3 {
			commitCacheEntry(t, pool, cache.Entry{
				Volume: vol, Path: "alice/user/" + vol + "-" + string(rune('a'+i)), Size: 4, State: cache.StateClean,
			})
		}
	}
	if n := len(pool.Entries()); n != 9 {
		t.Fatalf("夹具条目 = %d，want 9", n)
	}
	if err := w.DeletePoolRuntime(cacheWiringTestPool, false); err != nil {
		t.Fatalf("DeletePoolRuntime: %v", err)
	}
	if n := len(pool.Entries()); n != 0 {
		t.Fatalf("删池后仍有条目残留：%d，want 0（漏清某个卷）", n)
	}
}

// TestCachePoolsCreateAPI_RejectsNegativeTTL 锁定创建池 API 不静默吞负 TTL：
// 池级 ttl_verify_seconds<0 与规则 ttl_seconds<0 此前被 toDecl 的 `if >0` 过滤成 0
// （等于缺省/无限制），绕过 YAML 校验的「不能为负」fail-closed 规则。
func TestCachePoolsCreateAPI_RejectsNegativeTTL(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	h := newCacheOpsHandlers(t, w)
	routes := cacheAdminRoutes(h)

	cases := []struct {
		name string
		req  cachePoolCreateRequest
	}{
		{
			name: "pool-ttl-verify-negative",
			req: cachePoolCreateRequest{
				Name: "neg-ttl-pool", Storages: []cacheStorageRequest{{Path: t.TempDir(), MaxBytes: 1 << 20}},
				TTLVerifySec: -1,
			},
		},
		{
			name: "policy-ttl-negative",
			req: cachePoolCreateRequest{
				Name: "neg-ttl-rule", Storages: []cacheStorageRequest{{Path: t.TempDir(), MaxBytes: 1 << 20}},
				Policy: []cachePolicyRequest{{Match: "^s/", Action: "cache", Part: "window", TTLSec: -1}},
			},
		},
	}
	for _, tc := range cases {
		body, err := json.Marshal(tc.req)
		if err != nil {
			t.Fatalf("%s marshal: %v", tc.name, err)
		}
		rr := httptest.NewRecorder()
		routes.ServeHTTP(rr, cacheAdminReq(t, string(accesskey.RoleAdmin), http.MethodPost, "/api/cache/pools", string(body)))
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("%s: POST = %d, want 400 (body=%s)", tc.name, rr.Code, rr.Body.String())
		}
		if w.PoolByName(tc.req.Name) != nil {
			t.Fatalf("%s: 400 不应创建运行期池", tc.name)
		}
		if w.cfg.UICachePool(tc.req.Name) {
			t.Fatalf("%s: 400 不应写入覆盖声明", tc.name)
		}
	}
}

// errAfterJSONReader 首次给出完整 JSON，第二次读返回校验错误（模拟 bodyValidator 在 EOF
// 处发现 SproxySig 哈希不匹配 / 读失败）。
type errAfterJSONReader struct {
	data []byte
	off  int
}

func (r *errAfterJSONReader) Read(p []byte) (int, error) {
	if r.off < len(r.data) {
		n := copy(p, r.data[r.off:])
		r.off += n
		return n, nil
	}
	return 0, errors.New("body checksum mismatch")
}
func (r *errAfterJSONReader) Close() error { return nil }

// TestDecodeCachePoolCreateRequest_StrictBody 锁定创建缓存池请求体校验：
//   - 未知字段不得静默忽略（拼写错误会悄悄改语义）；
//   - 尾部多余 JSON/垃圾不得忽略；
//   - 必须读到 EOF 触发 SproxySig bodyValidator 的哈希校验（否则篡改被放行）。
func TestDecodeCachePoolCreateRequest_StrictBody(t *testing.T) {
	t.Parallel()
	valid := `{"name":"p1","storages":[{"path":"/tmp/cache-store"}]}`
	cases := []struct {
		name string
		body string
	}{
		{"unknown_field", `{"name":"p1","storages":[{"path":"/tmp/cache-store"}],"typo":1}`},
		{"trailing_json", valid + `{"extra":1}`},
		{"trailing_garbage", valid + `garbage`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/cache/pools", strings.NewReader(c.body))
			if _, ok := decodeCachePoolCreateRequest(rec, req); ok {
				t.Fatalf("%s：非法请求体必须拒绝", c.name)
			}
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s：status=%d, want 400", c.name, rec.Code)
			}
		})
	}
	t.Run("body_validator_eof_error", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/cache/pools", nil)
		req.Body = &errAfterJSONReader{data: []byte(valid)}
		if _, ok := decodeCachePoolCreateRequest(rec, req); ok {
			t.Fatal("bodyValidator 在 EOF 报错时必须拒绝（不得只 Decode 不读到 EOF）")
		}
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status=%d, want 400", rec.Code)
		}
	})
}
