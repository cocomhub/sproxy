// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package ops

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"
)

// TestUsageReportAllowedOwner_PrincipalAdminRole 管理主体以 Principal.Role=admin 注入时
// （与审计读面 / 全仓 requireRole 同口径）应可跨 owner 查询，不依赖凭据环查 AK 成功。
func TestUsageReportAllowedOwner_PrincipalAdminRole(t *testing.T) {
	t.Parallel()
	u := NewUsageReport(UsageReportDeps{IsAdmin: func(string) bool { return false }})
	req := httptest.NewRequest(http.MethodGet, "/api/usage/report?owner=alice", nil)
	ctx := authn.WithActor(req.Context(), "root-ak")
	ctx = authn.WithPrincipal(ctx, &authn.Principal{Owner: "root-ak", Role: "admin"})
	req = req.WithContext(ctx)
	owner, all, ok := u.allowedOwner(req)
	if !ok || owner != "alice" || all {
		t.Fatalf("Principal.Role=admin 应允许查他人：got owner=%q all=%v ok=%v", owner, all, ok)
	}
	// 非 admin 仍不得跨 owner
	req2 := httptest.NewRequest(http.MethodGet, "/api/usage/report?owner=alice", nil)
	req2 = req2.WithContext(authn.WithActor(req2.Context(), "alice2"))
	if _, _, ok := u.allowedOwner(req2); ok {
		t.Fatal("普通用户跨 owner 查询应被拒")
	}
}
