// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package auditview

// routes_test.go 锁定本域 HTTP 面的两条契约（Phase 6 / 判据 52）：
//   1. 路由表是**单一声明点**：3 条端点的方法/路径/两端分类逐字（迁移不得改对外行为）；
//   2. 读面权限门：未注入 ReadAllowed ⇒ 一律拒绝（fail-closed，不因未装配而放行）。

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/router"
)

// TestRoutes_TableShape 锁定路由表：3 条、方法与路径逐字、分类固定（ClassAuth / ClassTunnel）。
func TestRoutes_TableShape(t *testing.T) {
	t.Parallel()
	want := map[string]bool{
		"GET /api/audit":          true,
		"GET /api/audit/export":   true,
		"GET /api/audit/cold/seg": true,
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
		if rt.Server != router.ClassAuth {
			t.Errorf("%s 的 Server 分类 = %q，want %q（迁移不得改分类）", key, rt.Server, router.ClassAuth)
		}
		if rt.Local != router.ClassTunnel {
			t.Errorf("%s 的 Local 分类 = %q，want tunnel（隧道内层裸注册）", key, rt.Local)
		}
		if rt.H == nil {
			t.Errorf("%s 的 handler 为 nil", key)
		}
	}
}

// TestHandlers_FailClosedWithoutReadAllowed 锁定：ReadAllowed 未注入 ⇒ 三个端点一律 403
// （审计读面必须 fail-closed；不得因为「忘了注入裁决」而变成公开读）。
func TestHandlers_FailClosedWithoutReadAllowed(t *testing.T) {
	t.Parallel()
	s := New(Deps{})
	cases := []struct {
		name string
		h    http.HandlerFunc
		path string
	}{
		{"list", s.HandleList, "/api/audit"},
		{"export", s.HandleExport, "/api/audit/export"},
		{"cold-seg", s.HandleColdSegment, "/api/audit/cold/seg"},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		tc.h(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s：未注入 ReadAllowed 应 403（fail-closed），got %d", tc.name, rec.Code)
		}
	}
}

// TestHandleList_EmptyWhenNoAuditService 锁定：审计未装配（Journal/Service 皆 nil）⇒
// 200 + 空 events + total 0（不是 404，读面契约）。
func TestHandleList_EmptyWhenNoAuditService(t *testing.T) {
	t.Parallel()
	s := New(Deps{ReadAllowed: func(*http.Request) bool { return true }})
	rec := httptest.NewRecorder()
	s.HandleList(rec, httptest.NewRequest(http.MethodGet, "/api/audit", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("未装配审计应 200（空列表），got %d body=%s", rec.Code, rec.Body.String())
	}
}

// TestFilterFromQuery_TimeParsing 锁定统一过滤条件映射：时间非法 ⇒ ok=false（调用方 400）。
func TestFilterFromQuery_TimeParsing(t *testing.T) {
	t.Parallel()
	if _, ok := FilterFromQuery(map[string][]string{"since": {"not-a-time"}}, "since"); ok {
		t.Fatal("非法时间应 ok=false")
	}
	f, ok := FilterFromQuery(map[string][]string{
		"action": {"ai."}, "actor": {"alice"}, "since": {"2026-09-01T12:00:00Z"},
	}, "since")
	if !ok || f.Action != "ai." || f.Actor != "alice" || f.Since.IsZero() {
		t.Fatalf("过滤条件映射不符: %+v ok=%v", f, ok)
	}
}
