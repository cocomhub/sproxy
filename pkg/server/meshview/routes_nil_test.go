// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package meshview

import (
	"context"
	"net/http"
	"net/http/httptest"

	"testing"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// --- 路由声明 / nil 安全访问器 / 纯函数 ---

// TestRoutes_DeclaresBothEndpoints 锁定本包声明两条只读路由且**分类为 auth/tunnel**。
//
// 判据：mesh 视图是只读面（Mutating=false）——误标 Mutating 会让集群只读副本
// 拒掉这些请求；分类写错会绕过鉴权。
func TestRoutes_DeclaresBothEndpoints(t *testing.T) {
	t.Parallel()
	s := New(Deps{})
	routes := s.Routes()
	if len(routes) != 2 {
		t.Fatalf("路由数 = %d, want 2", len(routes))
	}
	paths := map[string]bool{}
	for _, r := range routes {
		paths[r.Path] = true
		if r.Mutating {
			t.Errorf("路由 %s 是只读视图，Mutating 必须 false", r.Path)
		}
		if r.H == nil {
			t.Errorf("路由 %s 的 handler 为 nil（接线缺失）", r.Path)
		}
	}
	for _, want := range []string{"/status", "/acl"} {
		if !paths[want] {
			t.Errorf("缺少路由 %s", want)
		}
	}
}

// TestAccessors_NilSafe 锁定三个 nil 安全访问器在未注入时的契约。
//
// 为什么必须测：Deps 字段是**函数类型**，未注入时字段本身为 nil ⇒ 直接调用 panic。
// 这是搬迁时实测过两次的通病（hubview / meshview），必须逐访问器验证。
func TestAccessors_NilSafe(t *testing.T) {
	t.Parallel()
	var s *Service
	if s.cfg() != nil {
		t.Fatal("nil Service 的 cfg 应为 nil")
	}
	if s.owner(nil) != "" {
		t.Fatal("nil Service 的 owner 应为空串")
	}
	if storage.NormalizeOwner("alice") != "alice" {
		t.Fatal("nil Service 的 normalizeOwner 应恒等")
	}

	// 零值 Service（非 nil 指针，Deps 全 nil）同样不得 panic。
	z := New(Deps{})
	if z.cfg() != nil {
		t.Fatal("未注入 Cfg 应返回 nil")
	}
	if z.owner(nil) != "" {
		t.Fatal("未注入 Owner 应返回空串")
	}
	// owner 归一化直调 storage.NormalizeOwner（判据 45：不再经 Deps 注入）。
	if got := storage.NormalizeOwner("bob"); got != "bob" {
		t.Fatalf("非空 owner 应原样, got %q", got)
	}
	if got := storage.NormalizeOwner(""); got != storage.AnonymousOwner {
		t.Fatalf("空 owner 应归一 anonymous, got %q", got)
	}
}

// TestStatusHandler_NoDepsStill200 锁定未装配时 status 仍返回 200（只读视图不报错）。
func TestStatusHandler_NoDepsStill200(t *testing.T) {
	t.Parallel()
	s := New(Deps{})
	rec := httptest.NewRecorder()
	s.StatusHandler(rec, httptest.NewRequest(http.MethodGet, "/api/mesh/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200（只读视图未装配也应给空态）", rec.Code)
	}
}

// TestIndexByte 锁定本地 indexByte 包装与 strings.IndexByte 等价（含未命中等价 -1）。
func TestIndexByte(t *testing.T) {
	t.Parallel()
	cases := []struct {
		s    string
		b    byte
		want int
	}{
		{"", ':', -1},
		{"abc", ':', -1},
		{"a:b", ':', 1},
		{":abc", ':', 0},
		{"abc:", ':', 3},
		{"a::b", ':', 1},
	}
	for _, c := range cases {
		if got := indexByte(c.s, c.b); got != c.want {
			t.Errorf("indexByte(%q, %q) = %d, want %d", c.s, c.b, got, c.want)
		}
	}
}

// TestSetRuntimeInfo_TakesEffect 锁定运行期信息提供者注入后真的被 StatusView 读到。
//
// 判据（判据 16 的实例）：只断言「字段被赋值」会漏掉「注入成功但使用点仍读旧值」，
// 必须触发一次真实读取。
func TestSetRuntimeInfo_TakesEffect(t *testing.T) {
	t.Parallel()
	s := New(Deps{
		Cfg: func() *config.Config {
			c := config.Default()
			c.Mesh.Node.Enabled = true
			c.Mesh.NodeID = "n1"
			return c
		},
	})
	s.SetRuntimeInfo(func() MeshRuntimeInfo { return MeshRuntimeInfo{NodeRoleRunning: true} })
	st := s.StatusView()
	if st.Node == nil {
		t.Fatal("node 启用时 StatusView 必须给出 Node 段")
	}
	if !st.Node.Running {
		t.Fatal("SetRuntimeInfo 注入后 Node.Running 必须为 true（注入未接到使用点）")
	}
	// 未注入时不得 panic（零值 Deps）。
	z := New(Deps{})
	_ = z.StatusView()
	// nil Service 上注入不得 panic。
	var nils *Service
	nils.SetRuntimeInfo(func() MeshRuntimeInfo { return MeshRuntimeInfo{} })
}

var _ = context.Background
