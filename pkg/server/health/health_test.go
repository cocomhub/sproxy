// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package health

// health_test.go 锁定公开探针与基础端点的两条契约（Phase 6 / 判据 52）：
//   1. 路由表是**单一声明点**：5 条端点逐字（仅 srvMux，Local = ClassNone）；
//   2. 探针语义：/livez 恒 200；/readyz 与 /healthz 共用就绪检查（未就绪 503 + 原因）；
//      /version 输出构建元数据；/ 301 → /ui/v2/。

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/router"
)

// TestRoutes_TableShape 锁定路由表：5 条、方法与路径逐字、仅 srvMux 注册（Local=ClassNone）。
func TestRoutes_TableShape(t *testing.T) {
	t.Parallel()
	want := map[string]bool{
		"GET /livez":   true,
		"GET /readyz":  true,
		"GET /healthz": true,
		"GET /version": true,
		"GET /{$}":     true,
	}
	routes := New(Deps{}).Routes()
	if len(routes) != len(want) {
		t.Fatalf("路由数 = %d，want %d", len(routes), len(want))
	}
	for _, rt := range routes {
		key := rt.Method + " " + rt.Path
		if !want[key] {
			t.Fatalf("未登记的路由 %q（登记后才能迁移/新增）", key)
		}
		if rt.Server != router.ClassPublic {
			t.Errorf("%s 的 Server 分类 = %q，want public（迁移不得改分类）", key, rt.Server)
		}
		if rt.Local != router.ClassNone {
			t.Errorf("%s 的 Local 分类 = %q，want ClassNone（不注册到 localMux）", key, rt.Local)
		}
		if rt.H == nil {
			t.Errorf("%s 的 handler 为 nil", key)
		}
	}
}

// TestHandleLivez_AlwaysOK 锁定 /livez 是纯进程存活探针：恒 200 + "OK"。
func TestHandleLivez_AlwaysOK(t *testing.T) {
	t.Parallel()
	s := New(Deps{Ready: func() (bool, string) { return false, "broken" }})
	rec := httptest.NewRecorder()
	s.HandleLivez(rec, httptest.NewRequest(http.MethodGet, "/livez", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "OK" {
		t.Fatalf("livez 恒应 200 OK（不查依赖），got %d %q", rec.Code, rec.Body.String())
	}
}

// TestHandleReadyz_ReflectsCheck 锁定 /readyz 与 /healthz 共用就绪检查（未就绪 503 + 原因）。
func TestHandleReadyz_ReflectsCheck(t *testing.T) {
	t.Parallel()
	ok := true
	s := New(Deps{Ready: func() (bool, string) {
		if ok {
			return true, "OK"
		}
		return false, "UploadStore: stopped"
	}})

	rec := httptest.NewRecorder()
	s.HandleReadyz(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "OK" {
		t.Fatalf("就绪应 200 OK，got %d %q", rec.Code, rec.Body.String())
	}

	ok = false
	for _, h := range []http.HandlerFunc{s.HandleReadyz, s.HandleHealthz} {
		rec = httptest.NewRecorder()
		h(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("未就绪应 503，got %d", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "UploadStore") {
			t.Fatalf("503 响应应带具体原因，got %q", rec.Body.String())
		}
	}
}

// TestHandleReadyz_NilReadyDefaultsHealthy 锁定 nil 安全：未注入 Ready ⇒ 恒就绪（旧装配零回归）。
func TestHandleReadyz_NilReadyDefaultsHealthy(t *testing.T) {
	t.Parallel()
	s := New(Deps{})
	rec := httptest.NewRecorder()
	s.HandleReadyz(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("未注入 Ready 应 200，got %d", rec.Code)
	}
}

// TestHandleVersion_FormatsMetadata 锁定 /version 输出格式（text/plain，含两行元数据）。
func TestHandleVersion_FormatsMetadata(t *testing.T) {
	t.Parallel()
	s := New(Deps{Version: "v1.2.3", BuildAt: "2026-12-14"})
	rec := httptest.NewRecorder()
	s.HandleVersion(rec, httptest.NewRequest(http.MethodGet, "/version", nil))
	want := "Version: v1.2.3\nBuildAt: 2026-12-14\n"
	if rec.Code != http.StatusOK || rec.Body.String() != want {
		t.Fatalf("version 响应不符: %d %q（want %q）", rec.Code, rec.Body.String(), want)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("version Content-Type = %q，want text/plain", ct)
	}
}

// TestHandleRoot_RedirectsToV2 锁定 / 301 → /ui/v2/。
func TestHandleRoot_RedirectsToV2(t *testing.T) {
	t.Parallel()
	s := New(Deps{})
	rec := httptest.NewRecorder()
	s.HandleRoot(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusMovedPermanently {
		t.Fatalf("应 301，got %d", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "/ui/v2/" {
		t.Fatalf("Location = %q，want /ui/v2/", loc)
	}
}
