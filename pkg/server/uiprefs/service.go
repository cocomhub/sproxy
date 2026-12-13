// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package uiprefs

import (
	"context"
	"net/http"
	"sync"

	"github.com/cocomhub/sproxy/pkg/authn"

	"github.com/cocomhub/sproxy/pkg/storage"

	"github.com/cocomhub/sproxy/pkg/audit"
)

// Service 是用户维度页面配置的装配态（租户解析 + 审计 + 懒建存储）。
//
// 为什么用字段：两项装配态，装配期一次写入、之后只读；字段让包内测试可
// `&Service{}` 零值构造再逐项赋值。
type Service struct {
	// tenantFor 解析 owner 的租户根（owner 不可用 ⇒ nil，按默认处理）。
	tenantFor func(owner string) *storage.Tenant
	// emitEvent 落审计（装配层注入；nil ⇒ 不记录）。
	emitEvent func(ctx context.Context, evt Event)

	once  sync.Once
	store *uiPrefsStore
}

type Event = audit.Input

// SetTenantResolver 注入租户解析（nil ⇒ 配置读取回落默认值）。
func (s *Service) SetTenantResolver(fn func(owner string) *storage.Tenant) {
	if s == nil {
		return
	}
	s.tenantFor = fn
}

// SetEventSink 注入审计事件接收器（nil ⇒ 不记录）。
func (s *Service) SetEventSink(fn func(ctx context.Context, evt Event)) {
	if s == nil {
		return
	}
	s.emitEvent = fn
}

// requestOwner 解析请求归属（nil 安全）。
func (s *Service) requestOwner(r *http.Request) string {
	if s == nil {
		return ""
	}
	if r == nil { // 调用方可能传 nil（测试/诊断路径）；ctx 派生需要非 nil 请求
		return ""
	}
	return authn.ActorFrom(r.Context())
}

// recordAudit 上报一条事件（nil 安全）。
func (s *Service) recordAudit(ctx context.Context, evt Event) {
	if s == nil || s.emitEvent == nil {
		return
	}
	s.emitEvent(ctx, evt)
}

// msgInvalidRequestBody 是请求体校验失败的统一文案（与装配层同值）。
const msgInvalidRequestBody = "请求体不合法"
