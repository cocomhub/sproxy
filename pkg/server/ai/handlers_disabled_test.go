// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package ai

// handlers_disabled_test.go 锁定 AI 端点的**未启用/参数校验**分支（Phase 6 归域后测试随包搬）：
// 未启用 ⇒ 400「AI 洞察未启用」（零回归：未装配行为明确）；缺 filename / 路径穿越 ⇒ 400。

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/llmgate"
)

// aiReq 构造带 actor 的请求（handler 从 ctx 派生 owner）。
func aiReq(method, target, owner string) *http.Request {
	req := httptest.NewRequest(method, target, nil)
	return req.WithContext(authn.WithActor(req.Context(), owner))
}

// newInsightHandlers 构造只带洞察实例的 HTTP 面（其余能力 nil）。
func newInsightHandlers(ins *AIInsight) *HTTPHandlers {
	return NewHTTPHandlers(HTTPDeps{Insight: func() *AIInsight { return ins }})
}

func TestAIInsightHandler_Disabled(t *testing.T) {
	t.Parallel()
	// gate=nil → 端点 400「AI 洞察未启用」（零回归：未装配行为明确）
	h := newInsightHandlers(NewAIInsightWithGate(nil))
	req := httptest.NewRequest(http.MethodPost, "/api/ai/summarize?filename=a.txt", nil)
	rec := httptest.NewRecorder()
	h.HandleSummarize(rec, aiReq(http.MethodPost, req.URL.String(), "ownerA"))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("未启用应 400: %d", rec.Code)
	}
}

func TestAIInsightHandler_MissingFilename(t *testing.T) {
	t.Parallel()
	h := newInsightHandlers(NewAIInsightWithGate(&llmgate.Client{}))
	req := httptest.NewRequest(http.MethodPost, "/api/ai/summarize", nil)
	rec := httptest.NewRecorder()
	h.HandleSummarize(rec, aiReq(http.MethodPost, req.URL.String(), "ownerA"))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("缺 filename 应 400: %d", rec.Code)
	}
}

func TestAIInsightHandler_PathTraversal(t *testing.T) {
	t.Parallel()
	h := newInsightHandlers(NewAIInsightWithGate(&llmgate.Client{}))
	req := httptest.NewRequest(http.MethodPost, "/api/ai/summarize?filename=../etc/passwd", nil)
	rec := httptest.NewRecorder()
	h.HandleSummarize(rec, aiReq(http.MethodPost, req.URL.String(), "ownerA"))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("路径穿越应 400: %d", rec.Code)
	}
}
