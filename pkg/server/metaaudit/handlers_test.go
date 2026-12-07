// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package metaaudit

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// --- 两个 HTTP 面的分期契约（安全相关：未支持 ≠ 无异常） ---

func doVolReq(t *testing.T, h http.HandlerFunc, name, query string) *httptest.ResponseRecorder {
	t.Helper()
	target := "/api/volumes/" + name + "/meta-audit"
	if query != "" {
		target += "?" + query
	}
	req := httptest.NewRequest(http.MethodGet, target, nil)
	if name != "" {
		req.SetPathValue("name", name)
	}
	rr := httptest.NewRecorder()
	h(rr, req)
	return rr
}

// TestHandler_NoVolNameIsBadRequest 锁定缺卷名 ⇒ 400（不是 500 / 也不是空结果）。
func TestHandler_NoVolNameIsBadRequest(t *testing.T) {
	t.Parallel()
	s := New(Deps{})
	if rr := doVolReq(t, s.Handler, "", ""); rr.Code != http.StatusBadRequest {
		t.Fatalf("缺卷名 = %d, want 400", rr.Code)
	}
}

// TestHandler_NoVolSetIsBadRequest 锁定未装配卷集 ⇒ 400（能力不可用 ≠ 卷不存在）。
func TestHandler_NoVolSetIsBadRequest(t *testing.T) {
	t.Parallel()
	s := New(Deps{})
	if rr := doVolReq(t, s.Handler, "vault", ""); rr.Code != http.StatusBadRequest {
		t.Fatalf("未装配 = %d, want 400", rr.Code)
	}
}

// TestOrphansHandler_NoVolNameIsBadRequest 同上（孤儿审计面）。
func TestOrphansHandler_NoVolNameIsBadRequest(t *testing.T) {
	t.Parallel()
	s := New(Deps{})
	if rr := doVolReq(t, s.OrphansHandler, "", ""); rr.Code != http.StatusBadRequest {
		t.Fatalf("缺卷名 = %d, want 400", rr.Code)
	}
}

// TestOrphansHandler_NoVolSetIsBadRequest 同上（孤儿审计面）。
func TestOrphansHandler_NoVolSetIsBadRequest(t *testing.T) {
	t.Parallel()
	s := New(Deps{})
	rr := doVolReq(t, s.OrphansHandler, "vault", "")
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("未装配 = %d, want 400", rr.Code)
	}
	// 回包必须是 JSON（不是纯文本），便于前端区分「装配缺失」与「卷不存在」。
	var body map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("回包非 JSON: %s", rr.Body.String())
	}
	if body["success"] != false {
		t.Fatalf("success 应为 false, got %v", body["success"])
	}
}

// TestJobFor_ZeroValueRegistryUsable 锁定「未注入也返回可用任务句柄」。
//
// 为什么是「可用」而不是 nil（#1776 的教训）：jobreg.Registry 是**值类型、零值可用**，
// 刻意避免「只在 RegisterRoutes 里初始化 ⇒ 直接 &Handlers{} / New(Deps{}) 的测试路径
// 拿到 nil 并 panic」。如果这里返回 nil，生产/降级路径就会出现「审计面不可用」假象。
func TestJobFor_ZeroValueRegistryUsable(t *testing.T) {
	t.Parallel()
	s := New(Deps{})
	for _, name := range []string{"meta", "orphans"} {
		var got any
		if name == "meta" {
			got = s.metaAuditJobFor("vault")
		} else {
			got = s.orphanAuditJobFor("vault")
		}
		if got == nil {
			t.Fatalf("%sAuditJobFor 必须零值可用（不要依赖 RegisterRoutes 初始化）", name)
		}
	}
	// 同卷再取必须命中**同一实例**（单飞语义：重复取不得新建任务）。
	if a, b := s.metaAuditJobFor("vault"), s.metaAuditJobFor("vault"); a != b {
		t.Fatal("同名任务必须复用同一实例（同卷单飞）")
	}
	// 不同卷必须不同实例（不得跨卷共享进度）。
	if a, b := s.metaAuditJobFor("vault"), s.metaAuditJobFor("other"); a == b {
		t.Fatal("不同卷的任务必须相互独立")
	}
}
