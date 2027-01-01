// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package ai

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/llmgate"
	"github.com/cocomhub/sproxy/pkg/server/config"
)

// TestAIHandlers_AnonymousOwnerNormalized 锁定 AI 端点 owner 口径与 /api/ai/privacy 一致：
// 无 actor（回环无认证兜底）一律按 anonymous 租户，不得用空串作配额/缓存/抽样键；
// 否则 quota 返回 owner:""、匿名调用 ?owner=anonymous 被 403、隐私清单/清除看不到这些数据。
func TestAIHandlers_AnonymousOwnerNormalized(t *testing.T) {
	t.Parallel()
	ins := NewAIInsightWithGate(&llmgate.Client{})
	ins.SetQuota(NewAIQuota(config.AIQuotaConfig{Enabled: true, Default: config.AILimit{DailyCalls: 5}}, slog.Default()))
	_ = ins.Quota().CheckAndCharge("anonymous", 3)
	sampleOwner := ""
	h := NewHTTPHandlers(HTTPDeps{
		Insight: func() *AIInsight { return ins },
		Sample: func(_ context.Context, owner, _, _ string) (string, int64, error) {
			sampleOwner = owner
			return "", 0, ErrNotTextFile
		},
	})

	quotaCall := func(target string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.HandleQuota(rec, httptest.NewRequest(http.MethodGet, target, nil))
		return rec
	}
	if rec := quotaCall("/api/ai/quota"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"anonymous"`) {
		t.Fatalf("无 actor 配额 owner 应归一 anonymous，got %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := quotaCall("/api/ai/quota?owner=anonymous"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"anonymous"`) {
		t.Fatalf("无 actor 查自身 anonymous 配额应 200，got %d body=%s", rec.Code, rec.Body.String())
	}

	rec := httptest.NewRecorder()
	h.HandleSummarize(rec, httptest.NewRequest(http.MethodPost, "/api/ai/summarize?filename=a.txt", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("非文本文件应 400，got %d", rec.Code)
	}
	if sampleOwner != "anonymous" {
		t.Fatalf("抽样 owner 应归一 anonymous，got %q", sampleOwner)
	}
}
