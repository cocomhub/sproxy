// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"
)

// TestCloudTaskHandler_UnauthenticatedPrincipalScopedToAnonymous 锁定回环无认证兜底
// （Principal{Role:user} 且 actor 空）不得按「空 owner=admin」查看/操作所有租户的云端任务；
// 普通用户只能看到 anonymous 租户；显式 admin 角色 / 无 Principal 旧直调仍保留全量管理语义。
func TestCloudTaskHandler_UnauthenticatedPrincipalScopedToAnonymous(t *testing.T) {
	t.Parallel()
	env := newOwnerCloudEnv(t)
	env.createCloudTaskAs(t, "ak-A", env.src("/a.zip"))
	env.createCloudTaskAs(t, "ak-B", env.src("/b.zip"))

	req := httptest.NewRequest(http.MethodGet, "/api/cloud/tasks", nil)
	req = req.WithContext(authn.WithPrincipal(req.Context(), &authn.Principal{Role: "user"}))
	rec := httptest.NewRecorder()
	env.h.cloudTaskHandler(env.h.cloudTaskService().ListTasks)(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("ListTasks status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Tasks []json.RawMessage `json:"tasks"`
		Total int               `json:"total"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析列表失败: %v body=%s", err, rec.Body.String())
	}
	if resp.Total != 0 || len(resp.Tasks) != 0 {
		t.Fatalf("无 actor 的普通用户不得看到他人云任务（应为 anonymous 空列表），got total=%d body=%s", resp.Total, rec.Body.String())
	}

	// 显式 admin 角色（无 actor）仍可全量列表。
	reqAdmin := httptest.NewRequest(http.MethodGet, "/api/cloud/tasks", nil)
	reqAdmin = reqAdmin.WithContext(authn.WithPrincipal(reqAdmin.Context(), &authn.Principal{Role: "admin"}))
	recAdmin := httptest.NewRecorder()
	env.h.cloudTaskHandler(env.h.cloudTaskService().ListTasks)(recAdmin, reqAdmin)
	var adminResp struct {
		Total int `json:"total"`
	}
	if err := json.NewDecoder(strings.NewReader(recAdmin.Body.String())).Decode(&adminResp); err != nil {
		t.Fatalf("解析 admin 列表失败: %v", err)
	}
	if adminResp.Total != 2 {
		t.Fatalf("admin 应见全部 2 条云任务，got %d body=%s", adminResp.Total, recAdmin.Body.String())
	}
	// 经 SproxySig 认证的 admin（角色 admin 且 actor 非空）仍须见全量，不能被 actor 当成普通租户。
	reqAdminActor := httptest.NewRequest(http.MethodGet, "/api/cloud/tasks", nil)
	ctx := authn.WithActor(reqAdminActor.Context(), "admin-ak")
	ctx = authn.WithPrincipal(ctx, &authn.Principal{Role: "admin"})
	reqAdminActor = reqAdminActor.WithContext(ctx)
	recAdminActor := httptest.NewRecorder()
	env.h.cloudTaskHandler(env.h.cloudTaskService().ListTasks)(recAdminActor, reqAdminActor)
	if recAdminActor.Code != http.StatusOK {
		t.Fatalf("admin+actor ListTasks status=%d body=%s", recAdminActor.Code, recAdminActor.Body.String())
	}
	var adminActorResp struct {
		Total int `json:"total"`
	}
	if err := json.NewDecoder(strings.NewReader(recAdminActor.Body.String())).Decode(&adminActorResp); err != nil {
		t.Fatalf("解析 admin+actor 列表失败: %v", err)
	}
	if adminActorResp.Total != 2 {
		t.Fatalf("admin+actor 应见全部 2 条云任务，got %d body=%s", adminActorResp.Total, recAdminActor.Body.String())
	}
}
