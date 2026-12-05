// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package trash

import (
	"encoding/json"
	"testing"
)

// TestRoutes_Contract 锁定回收站面的**路由契约**（路径 / 方法 / 写面标记）。
//
// 为什么锁：这 4 条路由此前由装配根 `trashRoutes()` 声明（方法表达式），下放后改为
// 本包 `Routes()` —— 一旦路径或 Mutating 标记写错，R38 分类表会与实际挂载漂移，
// 且「写面」判定错误会让只读副本上的写请求被放行。
func TestRoutes_Contract(t *testing.T) {
	t.Parallel()
	want := map[string]bool{ // "METHOD path" → Mutating
		"GET ":          false,
		"POST /restore": true,
		"DELETE ":       true,
		"POST /empty":   true,
	}
	got := map[string]bool{}
	for _, rt := range New(Deps{}).Routes() {
		got[rt.Method+" "+rt.Path] = rt.Mutating
	}
	if len(got) != len(want) {
		t.Fatalf("路由条数 = %d，期望 %d（got=%v）", len(got), len(want), got)
	}
	for k, v := range want {
		g, ok := got[k]
		if !ok {
			t.Errorf("缺少路由 %q", k)
			continue
		}
		if g != v {
			t.Errorf("路由 %q Mutating = %v，期望 %v", k, g, v)
		}
	}
}

// TestRoutePrefix 前缀是对外契约（改它等于改 API）。
func TestRoutePrefix(t *testing.T) {
	t.Parallel()
	if RoutePrefix != "/api/trash" {
		t.Fatalf("RoutePrefix = %q，期望 /api/trash（对外 API 契约）", RoutePrefix)
	}
}

// TestResponse_JSONFieldNames 回包字段名是对外契约：必须与服务端 `UploadResponse` 一致。
func TestResponse_JSONFieldNames(t *testing.T) {
	t.Parallel()
	b, err := json.Marshal(response{Success: true, Message: "ok"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if string(b) != `{"success":true,"message":"ok"}` {
		t.Fatalf("回包 JSON = %s，期望 {\"success\":true,\"message\":\"ok\"}（客户端按此字段名解析）", b)
	}
}
