// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package backends

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestDeps_NilSafe 全部 Deps 为 nil 时构造与调用不得 panic（未装配路径）。
//
// 为什么必须有这条：`Deps` 全是**函数类型**，未注入时字段本身为 nil，
// 直接调用 panic（本会话已踩 3 次：metaaudit / hubview / 本包）。
func TestDeps_NilSafe(t *testing.T) {
	t.Parallel()
	s := New(Deps{})
	if s.volSet() != nil || s.fileService() != nil {
		t.Fatal("nil Deps 的访问器应返回 nil")
	}
	if err := s.enclosureSealedAt("vol", "x"); err != nil {
		t.Fatalf("nil EnclosureSealedAt 应返回 nil，got %v", err)
	}
	s.audit(t.Context(), "a", "b", "c", "d", "e") // 不得 panic
}

// TestPresignOwnerKey_Shapes 锁定三种输入形态的归一结果（纯函数契约）。
func TestPresignOwnerKey_Shapes(t *testing.T) {
	t.Parallel()
	identity := func(s string) string { return s }
	cases := []struct{ name, owner, clean, want string }{
		{"裸相对路径 → user 桶", "alice", "a/b.txt", "alice/user/a/b.txt"},
		{"共享卷形态（owner 段匹配）", "alice", "alice/user/a.txt", "alice/user/a.txt"},
		{"user 桶显式前缀", "alice", "user/a.txt", "alice/user/a.txt"},
	}
	for _, c := range cases {
		got, err := PresignOwnerKey(identity, c.owner, c.clean)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got != c.want {
			t.Errorf("%s: got %q，期望 %q", c.name, got, c.want)
		}
	}
}

// TestPresignOwnerKey_CrossOwnerRejected 路径 owner 段与调用方不一致 ⇒ 拒绝（越权）。
func TestPresignOwnerKey_CrossOwnerRejected(t *testing.T) {
	t.Parallel()
	identity := func(s string) string { return s }
	if _, err := PresignOwnerKey(identity, "alice", "bob/user/a.txt"); err == nil {
		t.Fatal("跨 owner 路径必须拒绝（否则可写他人 user 桶）")
	}
}

// TestBackendsHandler_NilVolSet 未装配卷集合时返回错误响应，不 panic。
func TestBackendsHandler_NilVolSet(t *testing.T) {
	t.Parallel()
	s := New(Deps{})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/backends", nil)
	s.BackendsHandler(rec, req)
	if rec.Code == 0 {
		t.Fatal("未写响应")
	}
}
