// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package syncview

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"
)

// TestHandleListTasks_PrincipalUserScopedToAnonymous 锁定回环无认证兜底（Principal{Role:user}
// 且 actor 空）不得按「空 owner=管理员」看到所有租户的同步任务；显式 admin 角色仍全量。
func TestHandleListTasks_PrincipalUserScopedToAnonymous(t *testing.T) {
	t.Parallel()
	svc, _ := newSyncViewFixture(t, nil)
	code, body := do(t, svc.HandleCreateTask, http.MethodPost, "/api/sync/tasks", createBody("d1"), "alice")
	if code != http.StatusCreated {
		t.Fatalf("创建 alice 任务失败: %d %v", code, body)
	}

	call := func(role string) map[string]any {
		r := httptest.NewRequest(http.MethodGet, "/api/sync/tasks", nil)
		if role != "" {
			r = r.WithContext(authn.WithPrincipal(r.Context(), &authn.Principal{Role: role}))
		}
		rec := httptest.NewRecorder()
		svc.HandleListTasks(rec, r)
		if rec.Code != http.StatusOK {
			t.Fatalf("ListTasks status=%d body=%s", rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("解析失败: %v body=%s", err, rec.Body.String())
		}
		return out
	}

	userOut := call("user")
	if tasks, _ := userOut["tasks"].([]any); len(tasks) != 0 {
		t.Fatalf("无 actor 的普通用户不得看到 alice 的同步任务: %v", userOut)
	}
	adminOut := call("admin")
	if tasks, _ := adminOut["tasks"].([]any); len(tasks) != 1 {
		t.Fatalf("admin 角色应见全部 1 条任务: %v", adminOut)
	}
}

// TestSyncOwnerFor_AdminRolePrecedesActor 锁定 SproxySig admin（Role=admin 且 actor 非空）
// 仍按全量 owner（""）处理，不能被 actor 当成普通租户。
func TestSyncOwnerFor_AdminRolePrecedesActor(t *testing.T) {
	t.Parallel()
	r := req(http.MethodGet, "/api/sync/tasks", "admin-ak")
	r = r.WithContext(authn.WithPrincipal(r.Context(), &authn.Principal{Role: "admin"}))
	if got := syncOwnerFor(r); got != "" {
		t.Fatalf("admin+actor owner = %q，want 空（全量）", got)
	}
}
