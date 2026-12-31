// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumeinspect

// accessors_and_errors_test.go 补 `pkg/server/volumeinspect` 的访问器/边界与 trace 缓存
// 容量分支（此前 `SetVolSet`/`SetLogger`/`loggerOrDefault` 0%，`cacheTrace` 50%、
// `inspectorFor` 58%、`requestOwner` 60%、`traceKeyFor` 62.5%）。

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/authn"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// TestInspectAccessors_NilSafe：注入器与访问器对 nil 接收者/未装配都零 panic。
func TestInspectAccessors_NilSafe(t *testing.T) {
	t.Parallel()
	var nilSvc *Service
	nilSvc.SetVolSet(func() *registry.Set { return nil }) // 不得 panic
	nilSvc.SetLogger(testLogger())
	if got := nilSvc.set(); got != nil {
		t.Fatalf("nil 接收者 set() 应 nil，got %v", got)
	}
	if got := nilSvc.requestOwner(httptest.NewRequest(http.MethodGet, "/x", nil)); got != "" {
		t.Fatalf("nil 接收者 requestOwner 应为空，got %q", got)
	}
	if got := nilSvc.loggerOrDefault(); got == nil {
		t.Fatal("nil 接收者 loggerOrDefault 不得为 nil")
	}

	svc := &Service{}
	if got := svc.set(); got != nil {
		t.Fatalf("未注入 volSet 时 set() 应 nil，got %v", got)
	}
	if got := svc.loggerOrDefault(); got == nil {
		t.Fatal("未注入 logger 时 loggerOrDefault 不得为 nil")
	}
	// nil 请求不得 panic（诊断路径会传 nil）。
	if got := svc.requestOwner(nil); got != "" {
		t.Fatalf("nil 请求 requestOwner 应为空，got %q", got)
	}
	svc.SetVolSet(func() *registry.Set { return nil })
	if got := svc.set(); got != nil {
		t.Fatalf("volSet 返回 nil 时 set() 应 nil，got %v", got)
	}
	svc.SetLogger(testLogger())
	if svc.loggerOrDefault() == nil {
		t.Fatal("注入 logger 后不得为 nil")
	}
}

// TestTraceKeyFor_EdgeCases：空 path = 卷根（不映射）；卷集未装配 404；卷未知 404；
// 非法用户路径 400。
func TestTraceKeyFor_EdgeCases(t *testing.T) {
	t.Parallel()
	req := func(target string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, target, nil)
		return r.WithContext(authn.WithActor(r.Context(), "alice"))
	}

	// 未装配 volSet。
	rec := httptest.NewRecorder()
	if key, ok := (&Service{}).traceKeyFor(rec, req("/api/volumes/plain/trace?path=a")); ok || key != "" {
		t.Fatalf("未装配卷集应拒，got (%q,%v)", key, ok)
	}
	if rec.Code != http.StatusNotFound {
		t.Fatalf("未装配卷集应 404，got %d", rec.Code)
	}

	// 空 path ⇒ ("", true)（卷根不映射，不发省却卷集）。
	rec = httptest.NewRecorder()
	if key, ok := (&Service{}).traceKeyFor(rec, req("/api/volumes/plain/trace")); !ok || key != "" {
		t.Fatalf("空 path 应 (\"\",true)，got (%q,%v)", key, ok)
	}

	// 卷未知 ⇒ 404；非法用户路径 ⇒ 400。
	set := registry.NewSet([]volume.Volume{{Name: "plain", Type: volume.TypeLocal}}, nil, nil, nil, "plain")
	t.Cleanup(func() { _ = set.Close() })
	svc := &Service{volSet: func() *registry.Set { return set }, logger: testLogger()}

	r := httptest.NewRequest(http.MethodGet, "/api/volumes/ghost/trace?path=a", nil)
	r = r.WithContext(authn.WithActor(r.Context(), "alice"))
	r.SetPathValue("name", "ghost")
	rec = httptest.NewRecorder()
	if _, ok := svc.traceKeyFor(rec, r); ok || rec.Code != http.StatusNotFound {
		t.Fatalf("未知卷应 404，got ok=%v code=%d", ok, rec.Code)
	}

	r = httptest.NewRequest(http.MethodGet, "/api/volumes/plain/trace?path=../escape", nil)
	r = r.WithContext(authn.WithActor(r.Context(), "alice"))
	r.SetPathValue("name", "plain")
	rec = httptest.NewRecorder()
	if _, ok := svc.traceKeyFor(rec, r); ok || rec.Code != http.StatusBadRequest {
		t.Fatalf("非法用户路径应 400，got ok=%v code=%d", ok, rec.Code)
	}
}

// TestInspectorFor_EdgeCases：空卷名 404；未装配卷集 501；无权 403；视图缺失 404。
func TestInspectorFor_EdgeCases(t *testing.T) {
	t.Parallel()
	req := func(volName, actor string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/api/volumes/x/trace", nil)
		r = r.WithContext(authn.WithActor(r.Context(), actor))
		if volName != "" {
			r.SetPathValue("name", volName)
		}
		return r
	}

	// 空卷名 ⇒ 404。
	rec := httptest.NewRecorder()
	if _, ok := (&Service{}).inspectorFor(rec, req("", "alice")); ok || rec.Code != http.StatusNotFound {
		t.Fatalf("空卷名应 404，got ok=%v code=%d", ok, rec.Code)
	}
	// 未装配卷集 ⇒ 501（配置/装配问题，而不是「卷不存在」）。
	rec = httptest.NewRecorder()
	if _, ok := (&Service{}).inspectorFor(rec, req("x", "alice")); ok || rec.Code != http.StatusNotImplemented {
		t.Fatalf("未装配卷集应 501，got ok=%v code=%d", ok, rec.Code)
	}

	// 无权卷 ⇒ 403。
	denied := volume.Volume{Name: "locked", Type: volume.TypeLocal,
		ACL: volume.ACL{Mode: volume.ModeAllow, Owners: map[string]struct{}{"bob": {}}}}
	set := registry.NewSet([]volume.Volume{denied}, nil, nil, nil, "locked")
	t.Cleanup(func() { _ = set.Close() })
	svc := &Service{volSet: func() *registry.Set { return set }, logger: testLogger()}
	rec = httptest.NewRecorder()
	if _, ok := svc.inspectorFor(rec, req("locked", "alice")); ok || rec.Code != http.StatusForbidden {
		t.Fatalf("无权卷应 403，got ok=%v code=%d", ok, rec.Code)
	}

	// 卷存在且授权，但无用户视图（本地卷无 root 登记）⇒ 404。
	rec = httptest.NewRecorder()
	if _, ok := svc.inspectorFor(rec, req("locked", "bob")); ok || rec.Code != http.StatusNotFound {
		t.Fatalf("视图缺失应 404，got ok=%v code=%d body=%s", ok, rec.Code, rec.Body.String())
	}
}

// TestWriteInspectError_Mapping：四类错误的状态码与文案（403/501/404/500）。
func TestWriteInspectError_Mapping(t *testing.T) {
	t.Parallel()
	svc := &Service{logger: testLogger()}
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"越界", syncpkg.ErrOutsideVolume, http.StatusForbidden},
		{"不支持", syncpkg.ErrUnsupported, http.StatusNotImplemented},
		{"不存在", fs.ErrNotExist, http.StatusNotFound},
		{"其它", errors.New("boom"), http.StatusInternalServerError},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/api/volumes/plain/trace", nil)
		svc.writeInspectError(rec, r, "volume_trace", "a", c.err)
		if rec.Code != c.want {
			t.Fatalf("%s：应 %d，got %d（%s）", c.name, c.want, rec.Code, rec.Body.String())
		}
	}
}

// TestCacheTrace_CapacityAndExpiry：nil 不入缓存；满容量时先清过期项、仍满则整体清空。
func TestCacheTrace_CapacityAndExpiry(t *testing.T) {
	t.Parallel()
	svc := &Service{logger: testLogger()}

	// nil trace 不得入缓存。
	svc.cacheTrace("k0", nil)
	if len(svc.traceCache) != 0 {
		t.Fatalf("nil trace 不应入缓存，got %d 条", len(svc.traceCache))
	}

	// 填满容量（全部新鲜）。
	for i := range traceCacheCap {
		key := "k" + strings.Repeat("x", 4) + string(rune('a'+i%26)) + string(rune('a'+i/26))
		svc.cacheTrace(key, &syncpkg.PathTrace{})
	}
	if len(svc.traceCache) != traceCacheCap {
		t.Fatalf("缓存应满 %d 条，got %d", traceCacheCap, len(svc.traceCache))
	}
	if len(svc.traceCache) >= traceCacheCap {
		// 再加一条：无过期项 ⇒ 整体 clear 后仅剩新条目。
		svc.cacheTrace("newest", &syncpkg.PathTrace{})
		if len(svc.traceCache) != 1 {
			t.Fatalf("满容量且无过期项应整体清空，got %d 条", len(svc.traceCache))
		}
		if _, ok := svc.traceCache["newest"]; !ok {
			t.Fatal("整体清空后应保留本次写入的条目")
		}
	}

	// 部分过期：应只删过期项（不整体清空）。
	svc.traceCache = make(map[string]traceCacheEntry, traceCacheCap)
	old := time.Now().Add(-2 * traceCacheTTL)
	svc.traceCache["expired"] = traceCacheEntry{trace: &syncpkg.PathTrace{}, at: old}
	for i := range traceCacheCap - 1 {
		key := "fresh" + string(rune('a'+i%26)) + string(rune('a'+i/26))
		svc.traceCache[key] = traceCacheEntry{trace: &syncpkg.PathTrace{}, at: time.Now()}
	}
	if len(svc.traceCache) != traceCacheCap {
		t.Fatalf("夹具应有 %d 条，got %d", traceCacheCap, len(svc.traceCache))
	}
	svc.cacheTrace("added", &syncpkg.PathTrace{})
	if _, ok := svc.traceCache["expired"]; ok {
		t.Fatal("过期条目应被清掉")
	}
	if len(svc.traceCache) != traceCacheCap {
		t.Fatalf("清理过期项后应仍为 %d 条，got %d", traceCacheCap, len(svc.traceCache))
	}
	if _, ok := svc.traceCache["added"]; !ok {
		t.Fatal("新条目应写入")
	}
	// 缓存命中：刚写入的 key 可读回。
	if tr, ok := svc.cachedTrace("added"); !ok || tr == nil {
		t.Fatalf("新增条目应可命中缓存，got ok=%v", ok)
	}
	// 过期条目不可命中。
	svc.traceCache["stale"] = traceCacheEntry{trace: &syncpkg.PathTrace{}, at: old}
	if _, ok := svc.cachedTrace("stale"); ok {
		t.Fatal("过期条目不得命中缓存")
	}
	_ = context.Background
}
