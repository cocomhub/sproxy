// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package ai

// handlers_quota_test.go 锁定 /api/ai/quota：未启用 400 + 启用返回用量（Phase 6 随实现迁入本包）。

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/server/config"
)

func TestAIQuotaEndpoint(t *testing.T) {
	t.Parallel()
	var ins *AIInsight
	h := NewHTTPHandlers(HTTPDeps{Insight: func() *AIInsight { return ins }})
	// 未启用 → 400
	req := httptest.NewRequest(http.MethodGet, "/api/ai/quota", nil)
	rec := httptest.NewRecorder()
	h.HandleQuota(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("未启用 code = %d, want 400", rec.Code)
	}
	// 启用 → 200 + usage
	ins = NewAIInsightWithGate(nil)
	ins.SetQuota(NewAIQuota(config.AIQuotaConfig{Enabled: true, Default: config.AILimit{DailyCalls: 5}}, slog.Default()))
	_ = ins.Quota().CheckAndCharge("ownerA", 10)
	req2 := httptest.NewRequest(http.MethodGet, "/api/ai/quota", nil)
	req2 = req2.WithContext(authn.WithActor(req2.Context(), "ownerA"))
	rec2 := httptest.NewRecorder()
	h.HandleQuota(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("启用 code = %d, want 200", rec2.Code)
	}
	body := rec2.Body.String()
	if !strings.Contains(body, "ownerA") || !strings.Contains(body, "calls") {
		t.Fatalf("quota 响应缺字段: %s", body)
	}
}
