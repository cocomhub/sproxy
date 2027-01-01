// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package ai

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/server/config"
)

// TestAIQuotaOwnerAuth_UsesPrincipalRole /api/ai/quota 跨 owner 查询应按 Principal.Role=admin
// 判定：actor 名为 "admin" 的普通用户不得越权查看他人配额；真实 admin 角色应可查看他人。
func TestAIQuotaOwnerAuth_UsesPrincipalRole(t *testing.T) {
	t.Parallel()
	ins := NewAIInsightWithGate(nil)
	ins.SetQuota(NewAIQuota(config.AIQuotaConfig{Enabled: true, Default: config.AILimit{DailyCalls: 5}}, slog.Default()))
	_ = ins.Quota().CheckAndCharge("victim", 10)
	h := NewHTTPHandlers(HTTPDeps{Insight: func() *AIInsight { return ins }})
	call := func(actor, role, owner string) (int, string) {
		req := httptest.NewRequest(http.MethodGet, "/api/ai/quota?owner="+owner, nil)
		ctx := authn.WithActor(req.Context(), actor)
		if role != "" {
			ctx = authn.WithPrincipal(ctx, &authn.Principal{Owner: actor, Role: role})
		}
		req = req.WithContext(ctx)
		rec := httptest.NewRecorder()
		h.HandleQuota(rec, req)
		return rec.Code, rec.Body.String()
	}
	if code, body := call("admin", string(accesskey.RoleUser), "victim"); code != http.StatusForbidden {
		t.Fatalf("actor 名为 admin 但 Role=user 不得查看他人配额：got %d body=%s", code, body)
	}
	if code, body := call("root-ak", string(accesskey.RoleAdmin), "victim"); code != http.StatusOK || !strings.Contains(body, `"victim"`) {
		t.Fatalf("Role=admin 应可查看他人配额：got %d body=%s", code, body)
	}
	if code, body := call("alice", string(accesskey.RoleUser), "victim"); code != http.StatusForbidden {
		t.Fatalf("普通用户查看他人配额应 403：got %d body=%s", code, body)
	}
}
