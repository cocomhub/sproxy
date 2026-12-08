// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretsview

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/cocomhub/sproxy/internal/slogutil"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// Service 是「owner 默认 secrets 卷」管理面的装配态。
//
// 为什么用字段：四项装配态、装配期一次写入之后只读；字段让包内测试可
// `&Service{}` 零值构造（与其它下放域同形）。
type Service struct {
	// tenant 解析 owner 的租户根（nil ⇒ 租户不可用，按 503 处理）。
	tenant           func(string) *storage.Tenant
	ownerOf          func(*http.Request) string
	normalizeOwnerFn func(string) string
	logger           *slog.Logger
	emitEvent        func(ctx context.Context, evt Event)
}

// Event 是本域的上报记录形态（装配层映射到 server.AuditEvent 落审计）。
type Event struct {
	Action     string
	Volume     string
	ObjectType string
	Object     string
	Result     string
	Detail     string
}

// 审计结果取值（与 pkg/audit.Result* 同值；包内自带避免跨域字面量 —— R35-c 只禁 Audit* 名）。
const (
	auditResultSuccess = "success"
	auditResultError   = "error"
)

// SetTenantResolver 注入租户解析（nil ⇒ 一律 503「secrets 卷不可用」）。
func (s *Service) SetTenantResolver(fn func(string) *storage.Tenant) {
	if s == nil {
		return
	}
	s.tenant = fn
}

// SetOwnerResolver 注入归属解析（nil ⇒ 空串/恒等）。
func (s *Service) SetOwnerResolver(ownerOf func(*http.Request) string, normalize func(string) string) {
	if s == nil {
		return
	}
	s.ownerOf = ownerOf
	s.normalizeOwnerFn = normalize
}

// SetLogger 注入日志器（nil ⇒ 默认）。
func (s *Service) SetLogger(l *slog.Logger) {
	if s == nil {
		return
	}
	s.logger = l
}

// SetEventSink 注入审计事件接收器（nil ⇒ 不记录）。
func (s *Service) SetEventSink(fn func(ctx context.Context, evt Event)) {
	if s == nil {
		return
	}
	s.emitEvent = fn
}

// tenantFor 解析租户（nil 安全）。
func (s *Service) tenantFor(owner string) *storage.Tenant {
	if s == nil || s.tenant == nil {
		return nil
	}
	return s.tenant(owner)
}

// requestOwner 解析请求归属（nil 安全）。
func (s *Service) requestOwner(r *http.Request) string {
	if s == nil || s.ownerOf == nil {
		return ""
	}
	return s.ownerOf(r)
}

// normalizeOwner 归一化 owner（nil 安全 ⇒ 恒等）。
func (s *Service) normalizeOwner(name string) string {
	if s == nil || s.normalizeOwnerFn == nil {
		return name
	}
	return s.normalizeOwnerFn(name)
}

// loggerOrDefault 返回日志器（nil 安全）。
func (s *Service) loggerOrDefault() *slog.Logger {
	if s == nil { // nil 接收者也要安全：搬迁/测试里存在未装配实例直接取日志器
		return slog.Default()
	}
	return slogutil.Default(s.logger)
}

// recordAudit 上报一条事件（nil 安全）。
func (s *Service) recordAudit(ctx context.Context, evt Event) {
	if s == nil || s.emitEvent == nil {
		return
	}
	s.emitEvent(ctx, evt)
}
