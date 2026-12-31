// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package fileops

// fileops_test.go 锁定域 HTTP 面的**两条契约**（Phase 6 / 判据 52）：
//   1. 未装配（Files 为 nil）⇒ 端点返回 **503**，不 panic（与 trash/share 等域一致）；
//   2. 路由表是**单一声明点**：12 条路由的分类/方法/路径必须与迁移前逐字一致
//      （迁移不得改对外行为，判据 32）。

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/router"
)

// TestService_UnassembledReturns503 锁定：任何端点在没有文件服务时都必须 503，
// 且响应体是 JSON（不是 panic / 空体）。
func TestService_UnassembledReturns503(t *testing.T) {
	t.Parallel()
	s := New(Deps{})                // Files = nil ⇒ 未装配
	h := http.HandlerFunc(s.Upload) // 任取一个端点即可代表 dispatch 骨架

	rr := httptest.NewRecorder()
	h(rr, httptest.NewRequest(http.MethodPost, "/upload", nil))

	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("未装配应 503，got %d", rr.Code)
	}
	if !strings.Contains(rr.Body.String(), "文件服务未装配") {
		t.Fatalf("503 响应应说明原因，got %q", rr.Body.String())
	}
}

// TestService_NilReceiverSafe 锁定 nil 接收者安全（Service 未构造就调用不 panic）。
func TestService_NilReceiverSafe(t *testing.T) {
	t.Parallel()
	var s *Service
	rr := httptest.NewRecorder()
	s.Delete(rr, httptest.NewRequest(http.MethodPost, "/delete", nil))
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil 接收者应 503，got %d", rr.Code)
	}
}

// TestRoutes_TableShape 锁定路由表：12 条、方法与路径逐字、两端分类固定
// （写面 ClassUser / 读面 ClassReader；隧道内层一律 ClassTunnel）。
//
// 表驱动而非逐条断言：新增/删除路由会同时触发 len 与集合比对。
func TestRoutes_TableShape(t *testing.T) {
	t.Parallel()
	want := map[string]struct {
		server router.Class
	}{
		"POST /upload":                {router.ClassUser},
		"POST /delete":                {router.ClassUser},
		"POST /rename":                {router.ClassUser},
		"GET /api/files":              {router.ClassReader},
		"GET /api/volumes/locate":     {router.ClassReader},
		"POST /mkdir":                 {router.ClassUser},
		"POST /rmdir":                 {router.ClassUser},
		"GET /api/files/search":       {router.ClassReader},
		"GET /api/search/semantic":    {router.ClassReader},
		"POST /api/tags":              {router.ClassUser},
		"GET /api/tags":               {router.ClassUser},
		"POST /api/batch/delete":      {router.ClassUser},
		"POST /api/batch/rename":      {router.ClassUser},
		"POST /api/checksums/rebuild": {router.ClassAuth},
		"GET /download":               {router.ClassReader},
		"HEAD /api/files/stat":        {router.ClassReader},
		"GET /api/files/locate":       {router.ClassReader},
	}
	routes := New(Deps{}).Routes()
	if len(routes) != len(want) {
		t.Fatalf("路由数 = %d，want %d（新增/删除路由必须同步本表）", len(routes), len(want))
	}
	for _, rt := range routes {
		key := rt.Method + " " + rt.Path
		w, ok := want[key]
		if !ok {
			t.Fatalf("未登记的路由 %q（登记后才能迁移/新增）", key)
		}
		if rt.Server != w.server {
			t.Errorf("%s 的 Server 分类 = %q，want %q（迁移不得改分类）", key, rt.Server, w.server)
		}
		if rt.Local != router.ClassTunnel {
			t.Errorf("%s 的 Local 分类 = %q，want tunnel（隧道内层裸注册）", key, rt.Local)
		}
		if rt.H == nil {
			t.Errorf("%s 的 handler 为 nil", key)
		}
	}
}
