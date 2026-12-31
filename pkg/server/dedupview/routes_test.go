// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package dedupview

// routes_test.go 锁定本域 HTTP 面的两条契约（Phase 6 / 判据 52）：
//   1. 路由表是**单一声明点**：方法/路径/两端分类逐字（迁移不得改对外行为，判据 32）；
//   2. 未装配（Store 为 nil）⇒ 200 + 空 groups（台账关闭的零回归语义），不 panic。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/server/router"
)

// TestRoutes_TableShape 锁定路由表：1 条、方法与路径逐字、分类固定（ClassAuth / ClassTunnel）。
func TestRoutes_TableShape(t *testing.T) {
	t.Parallel()
	routes := New(Deps{}).Routes()
	if len(routes) != 1 {
		t.Fatalf("路由数 = %d，want 1", len(routes))
	}
	rt := routes[0]
	if rt.Method != "GET" || rt.Path != "/dedup/report" {
		t.Fatalf("路由 = %s %s，want GET /dedup/report", rt.Method, rt.Path)
	}
	if rt.Server != router.ClassAuth {
		t.Errorf("Server 分类 = %q，want %q（迁移不得改分类）", rt.Server, router.ClassAuth)
	}
	if rt.Local != router.ClassTunnel {
		t.Errorf("Local 分类 = %q，want tunnel（隧道内层裸注册）", rt.Local)
	}
	if rt.H == nil {
		t.Error("handler 为 nil")
	}
}

// TestHandleReport_NoStoreReturnsEmptyLedger 锁定：Store 未注入（去重关闭）⇒ 200 +
// 空 groups 数组 + mode/owner 回显（零回归语义，不是 404/500）。
func TestHandleReport_NoStoreReturnsEmptyLedger(t *testing.T) {
	t.Parallel()
	s := New(Deps{}) // Store = nil
	req := httptest.NewRequest(http.MethodGet, "/api/dedup/report", nil)
	req = req.WithContext(authn.WithActor(req.Context(), "alice"))
	rec := httptest.NewRecorder()
	s.HandleReport(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("未启用台账应 200，got %d body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		Mode   string `json:"mode"`
		Owner  string `json:"owner"`
		Groups []any  `json:"groups"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是合法 JSON: %v（body=%s）", err, rec.Body.String())
	}
	if out.Mode != "ledger" || out.Owner != "alice" {
		t.Fatalf("mode/owner 回显不符: %+v", out)
	}
	if out.Groups == nil || len(out.Groups) != 0 {
		t.Fatalf("空台账应返回空 groups 数组（不是 null），got %v", out.Groups)
	}
}

// TestHandleReport_NilServiceSafe 锁定 nil 接收者安全（未构造就调用不 panic）。
func TestHandleReport_NilServiceSafe(t *testing.T) {
	t.Parallel()
	var s *Service
	req := httptest.NewRequest(http.MethodGet, "/api/dedup/report", nil)
	rec := httptest.NewRecorder()
	s.HandleReport(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("nil 接收者应退化为空台账 200，got %d", rec.Code)
	}
}

// TestHandleReport_InvalidModeRejected 锁定 mode 白名单：非 ledger/scan ⇒ 400 且文案列出合法取值。
func TestHandleReport_InvalidModeRejected(t *testing.T) {
	t.Parallel()
	s := New(Deps{})
	req := httptest.NewRequest(http.MethodGet, "/api/dedup/report?mode=deep", nil)
	rec := httptest.NewRecorder()
	s.HandleReport(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("mode 非法应 400，got %d", rec.Code)
	}
}
