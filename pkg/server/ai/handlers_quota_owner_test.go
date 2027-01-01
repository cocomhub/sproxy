// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package ai

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/server/config"
)

// TestAIQuotaEndpoint_OwnerAdminViaRoleAndNormalize 锁定 /api/ai/quota 的 owner 权限：
// 管理员判定必须来自 Principal.Role==admin（不能把 actor 字面量 "admin" 当管理员，
// 否则普通用户起名 admin 可窥探他人配额，而真实管理员账号取别名叫 root 反而被拒）；
// 无 actor 的请求按 anonymous 租户归一，不得借空 owner 跳过 ?owner= 校验。
func TestAIQuotaEndpoint_OwnerAdminViaRoleAndNormalize(t *testing.T) {
	t.Parallel()
	ins := NewAIInsightWithGate(nil)
	ins.SetQuota(NewAIQuota(config.AIQuotaConfig{Enabled: true, Default: config.AILimit{DailyCalls: 5}}, slog.Default()))
	_ = ins.Quota().CheckAndCharge("bob", 10)
	h := NewHTTPHandlers(HTTPDeps{Insight: func() *AIInsight { return ins }})

	call := func(actor, role, target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		ctx := req.Context()
		if actor != "" {
			ctx = authn.WithActor(ctx, actor)
		}
		if role != "" {
			ctx = authn.WithPrincipal(ctx, &authn.Principal{Role: role})
		}
		req = req.WithContext(ctx)
		rec := httptest.NewRecorder()
		h.HandleQuota(rec, req)
		return rec
	}

	if rec := call("admin", "user", "/api/ai/quota?owner=bob"); rec.Code != http.StatusForbidden {
		t.Fatalf("普通用户 actor=admin 查他人配额应 403，got %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := call("root", "admin", "/api/ai/quota?owner=bob"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"bob"`) {
		t.Fatalf("RoleAdmin 查 bob 配额应 200 且 owner=bob，got %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := call("", "", "/api/ai/quota?owner=bob"); rec.Code != http.StatusForbidden {
		t.Fatalf("无 actor 不得借空 owner 查 bob，got %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := call("", "", "/api/ai/quota"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"anonymous"`) {
		t.Fatalf("无 actor 自身配额 owner 应归一 anonymous，got %d body=%s", rec.Code, rec.Body.String())
	}
}
