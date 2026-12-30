// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// ai_wiring.go 是 AI 域 HTTP 面的**装配点**（Phase 6：HTTP 面已归域 pkg/server/ai）。
//
// 注入的窄能力：两个惰性访问器（Insight/Privacy）+ 抽样回调（装配态：卷解析）+ 审计出口。
// 放在独立文件而不并入 ai_alias.go：别名文件受 R51 棘轮约束（只减不增），装配代码不是别名。

import (
	"context"

	"github.com/cocomhub/sproxy/pkg/server/ai"
)

// aiHTTP 返回 AI 域 HTTP 面的实例（Phase 6：5 个端点在 pkg/server/ai/handlers.go）。
func (h *Handlers) aiHTTP() *ai.HTTPHandlers {
	return ai.NewHTTPHandlers(ai.HTTPDeps{
		Insight: func() *ai.AIInsight { return h.aiInsight },
		Privacy: func() *ai.AIPrivacy { return h.aiPrivacy },
		Sample:  h.aiSample,
		Audit: func(ctx context.Context, action, objectType, object, result, detail string) {
			h.RecordAudit(ctx, AuditEvent{Action: action, ObjectType: objectType, Object: object, Result: result, Detail: detail})
		},
		Logger: h.logger,
	})
}
