// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package syncview

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestService_NilSafe 锁定 nil/零值 Service 的全部直调入口不 panic。
//
// 判据 16：装配层以 `h.syncView.X(...)` 直调，部分测试/降级路径未装配 ⇒
// 不判 nil 就是 panic（E2E 曾以 EOF 暴露）。
func TestService_NilSafe(t *testing.T) {
	t.Parallel()
	var nils *Service
	nils.SetDeps(nil, nil, nil, nil, nil, nil, nil, nil)

	if nils.mgr() != nil || nils.conflicts() != nil || nils.tenant("a") != nil {
		t.Fatal("nil Service 的能力访问器应返回 nil")
	}
	if _, _, ok := nils.tenantRoot("a"); ok {
		t.Fatal("nil Service 的 tenantRoot 应 ok=false")
	}
	nils.audit(context.Background(), Record{})

	// handler 面：nil ⇒ 400「未配置」，不是 panic、也不是 500。
	for _, fn := range []http.HandlerFunc{
		nils.HandleCreateTask, nils.HandleListTasks, nils.HandleGetTask,
		nils.HandleCancelTask, nils.HandleRetryTask, nils.HandleDeleteTask,
		nils.HandleListConflicts, nils.HandleGetConflict, nils.HandleResolveConflict,
	} {
		rec := httptest.NewRecorder()
		fn(rec, httptest.NewRequest(http.MethodGet, "/api/sync/tasks", nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("未装配 handler = %d, want 400（body=%s）", rec.Code, rec.Body.String())
		}
	}
}

// TestService_ZeroValueIsUnconfigured 锁定零值 Service 与 nil 同语义（未配置）。
func TestService_ZeroValueIsUnconfigured(t *testing.T) {
	t.Parallel()
	z := &Service{}
	rec := httptest.NewRecorder()
	z.HandleListTasks(rec, httptest.NewRequest(http.MethodGet, "/api/sync/tasks", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("零值 Service = %d, want 400", rec.Code)
	}
}

// TestService_SetDepsTakesEffect 行为面验证注入真的生效（不只断言字段被赋值）。
func TestService_SetDepsTakesEffect(t *testing.T) {
	t.Parallel()
	var got Record
	s := &Service{}
	s.SetDeps(nil, nil, nil, nil, nil, nil, nil, func(_ context.Context, evt Record) { got = evt })
	s.audit(context.Background(), Record{Action: "probe"})
	if got.Action != "probe" {
		t.Fatal("SetDeps 注入的审计接收器未生效")
	}
}
