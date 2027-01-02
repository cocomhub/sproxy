// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package ops

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"
)

// TestUsageReportAllowedOwner_AnonymousSelfQuery 未认证（actor 空，归一 anonymous）主体显式查
// owner=anonymous 应为自己的数据（不得因空串 vs "anonymous" 比较误 403），跨 owner 仍拒。
func TestUsageReportAllowedOwner_AnonymousSelfQuery(t *testing.T) {
	t.Parallel()
	u := NewUsageReport(UsageReportDeps{IsAdmin: func(string) bool { return false }})
	req := httptest.NewRequest(http.MethodGet, "/api/usage/report?owner=anonymous", nil)
	req = req.WithContext(authn.WithActor(req.Context(), ""))
	owner, all, ok := u.allowedOwner(req)
	if !ok || all || owner != "anonymous" {
		t.Fatalf("anonymous 自查询应放行: owner=%q all=%v ok=%v", owner, all, ok)
	}
	req2 := httptest.NewRequest(http.MethodGet, "/api/usage/report?owner=alice", nil)
	req2 = req2.WithContext(authn.WithActor(req2.Context(), ""))
	if _, _, ok := u.allowedOwner(req2); ok {
		t.Fatal("anonymous 查 alice 必须 403")
	}
}
