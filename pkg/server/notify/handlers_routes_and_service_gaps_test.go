// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package notify

// handlers_routes_and_service_gaps_test.go 补齐通知域 HTTP 面此前 0% 的入口与装配访问器：
//   - NotifyHistoryHandler（0%）：未启用 400、limit 截断 + total/truncated、非法 limit 回落、
//     空历史 entries 为 []（非 null）；
//   - Endpoints / Routes（0%）：三条路由的方法/路径/Server/Local 分类/Mutating 与 handler 可调用；
//   - SetCenter / SetConfigGetter / loggerOrDefault（0%）与 nil 服务安全。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/router"
)

// TestNotifyHistoryHandler_HTTPContract 锁定历史端点的响应形状与截断契约。
func TestNotifyHistoryHandler_HTTPContract(t *testing.T) {
	t.Parallel()
	// 未启用：nil center ⇒ 400。
	var nilSvc *Service
	rec := httptest.NewRecorder()
	nilSvc.NotifyHistoryHandler(rec, httptest.NewRequest(http.MethodGet, "/api/notify/history", nil))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "notify 未启用") {
		t.Fatalf("未启用应 400，got %d body=%s", rec.Code, rec.Body.String())
	}
	// nil Service 的三个端点都不得 panic（回归：此前直接解引用 s.center）。
	for _, c := range []struct {
		name    string
		handler http.HandlerFunc
		method  string
		path    string
	}{
		{"history", nilSvc.NotifyHistoryHandler, http.MethodGet, "/api/notify/history"},
		{"test", nilSvc.NotifyTestHandler, http.MethodPost, "/api/notify/test"},
		{"feed", nilSvc.NotifyFeedHandler, http.MethodGet, "/api/notify/feed"},
	} {
		rec = httptest.NewRecorder()
		c.handler(rec, httptest.NewRequest(c.method, c.path, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("nil Service %s 应 400，got %d", c.name, rec.Code)
		}
	}
	empty := &Service{}
	rec = httptest.NewRecorder()
	empty.NotifyHistoryHandler(rec, httptest.NewRequest(http.MethodGet, "/api/notify/history", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("center=nil 应 400，got %d", rec.Code)
	}

	// 空历史：entries 必须是 [] 不是 null。
	ncEmpty := NewNotifyCenter(config.NotifyConfig{}, nil)
	t.Cleanup(ncEmpty.Close)
	svcEmpty := &Service{center: ncEmpty}
	rec = httptest.NewRecorder()
	svcEmpty.NotifyHistoryHandler(rec, httptest.NewRequest(http.MethodGet, "/api/notify/history", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"entries":[]`) {
		t.Fatalf("空历史应 200 且 entries=[]，got %d body=%s", rec.Code, rec.Body.String())
	}

	// 3 条历史：limit=2 截断并标注 total/truncated。
	nc := feedStub(t, time.Now(), 3)
	t.Cleanup(nc.Close)
	svc := &Service{center: nc}
	rec = httptest.NewRecorder()
	svc.NotifyHistoryHandler(rec, httptest.NewRequest(http.MethodGet, "/api/notify/history?limit=2", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("history 应 200，got %d", rec.Code)
	}
	var body struct {
		Entries   []HistoryEntry `json:"entries"`
		Total     int            `json:"total"`
		Truncated bool           `json:"truncated"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应非 JSON: %v body=%s", err, rec.Body.String())
	}
	if len(body.Entries) != 2 || body.Total != 3 || !body.Truncated {
		t.Fatalf("limit=2 应截断: len=%d total=%d truncated=%v", len(body.Entries), body.Total, body.Truncated)
	}

	// 非法/非正 limit 回落默认 100（不截断）。
	for _, q := range []string{"abc", "0", "-1"} {
		rec = httptest.NewRecorder()
		svc.NotifyHistoryHandler(rec, httptest.NewRequest(http.MethodGet, "/api/notify/history?limit="+q, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("limit=%s 应 200，got %d", q, rec.Code)
		}
		var b struct {
			Entries   []HistoryEntry `json:"entries"`
			Total     int            `json:"total"`
			Truncated bool           `json:"truncated"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil {
			t.Fatalf("limit=%s 响应非 JSON: %v", q, err)
		}
		if len(b.Entries) != 3 || b.Total != 3 || b.Truncated {
			t.Fatalf("limit=%s 应回落不截断: %+v", q, b)
		}
	}
}

// TestNotifyRoutesAndEndpoints 锁定路由表（方法/路径/分类/Mutating）与 Endpoints 绑定可调用。
func TestNotifyRoutesAndEndpoints(t *testing.T) {
	t.Parallel()
	if RoutePrefix != "/api/notify" {
		t.Fatalf("RoutePrefix = %q", RoutePrefix)
	}
	nc := feedStub(t, time.Now(), 1)
	t.Cleanup(nc.Close)
	svc := &Service{center: nc}
	eps := svc.Endpoints()
	if eps.History == nil || eps.Test == nil || eps.Feed == nil {
		t.Fatalf("Endpoints() 应返回全部非 nil handler: %+v", eps)
	}
	routes := Routes(eps)
	if len(routes) != 3 {
		t.Fatalf("应声明 3 条路由，got %d", len(routes))
	}
	want := []struct {
		method, path string
		mutating     bool
		server       router.Class
	}{
		{"GET", "/history", false, router.ClassAuth},
		{"POST", "/test", true, router.ClassAuth},
		{"GET", "/feed", false, router.ClassPublic},
	}
	for i, w := range want {
		got := routes[i]
		if got.Method != w.method || got.Path != w.path || got.Mutating != w.mutating || got.Server != w.server || got.Local != router.ClassTunnel {
			t.Fatalf("route[%d] 不符: %+v want %s %s mut=%v server=%v local=tunnel", i, got, w.method, w.path, w.mutating, w.server)
		}
		if got.H == nil {
			t.Fatalf("route[%d] handler 不应为 nil", i)
		}
		rec := httptest.NewRecorder()
		got.H(rec, httptest.NewRequest(got.Method, RoutePrefix+got.Path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("route[%d] %s %s 调用应 200，got %d body=%s", i, got.Method, got.Path, rec.Code, rec.Body.String())
		}
	}
}

// TestNotifyServiceSettersAndNilSafe 覆盖 SetCenter/SetConfigGetter/loggerOrDefault 与 nil 安全。
func TestNotifyServiceSettersAndNilSafe(t *testing.T) {
	t.Parallel()
	var nilSvc *Service
	nilSvc.SetCenter(nil)
	nilSvc.SetConfigGetter(nil)
	nilSvc.SetLogger(nil)
	nilSvc.SetEventSink(nil)
	nilSvc.recordAudit(t.Context(), Record{})
	if nilSvc.loggerOrDefault() == nil {
		t.Fatal("nil Service loggerOrDefault 应回落默认日志器")
	}
	if nilSvc.cfg() == nil {
		t.Fatal("nil Service cfg 应回落默认配置")
	}
	zero := &Service{}
	if zero.loggerOrDefault() == nil {
		t.Fatal("零值 Service loggerOrDefault 应回落默认日志器")
	}

	nc := feedStub(t, time.Now(), 1)
	t.Cleanup(nc.Close)
	customCfg := config.Default()
	customCfg.Notify.FeedMax = 7
	var audits []Record
	svc := &Service{}
	svc.SetCenter(nc)
	svc.SetConfigGetter(func() *config.Config { return customCfg })
	svc.SetEventSink(func(_ context.Context, evt Record) { audits = append(audits, evt) })
	if svc.center != nc {
		t.Fatal("SetCenter 应写入 center")
	}
	if got := svc.cfg(); got == nil || got.Notify.FeedMax != 7 {
		t.Fatalf("SetConfigGetter 应生效，got %+v", got)
	}
	rec := httptest.NewRecorder()
	svc.NotifyHistoryHandler(rec, httptest.NewRequest(http.MethodGet, "/api/notify/history", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("SetCenter 后 history 应 200，got %d", rec.Code)
	}
	svc.recordAudit(t.Context(), Record{Action: "x", Result: auditResultSuccess})
	if len(audits) != 1 || audits[0].Action != "x" {
		t.Fatalf("recordAudit 应调用 SetEventSink 注入函数: %+v", audits)
	}
	// 日志器显式注入后仍非 nil。
	svc.SetLogger(testLogger())
	if svc.loggerOrDefault() == nil {
		t.Fatal("SetLogger 后 loggerOrDefault 不应为 nil")
	}
}
