// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretsview

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/cocomhub/sproxy/pkg/authn"

	"github.com/cocomhub/sproxy/internal/slogutil"
	"github.com/cocomhub/sproxy/pkg/storage"

	"github.com/cocomhub/sproxy/pkg/audit"
)

// Service 是「owner 默认 secrets 卷」管理面的装配态。
//
// 为什么用字段：四项装配态、装配期一次写入之后只读；字段让包内测试可
// `&Service{}` 零值构造（与其它下放域同形）。
type Service struct {
	// tenant 解析 owner 的租户根（nil ⇒ 租户不可用，按 503 处理）。
	tenant func(string) *storage.Tenant
	// owner 归一化直接调 `storage.NormalizeOwner`（判据 45：导出纯函数不经 Deps 注入）。
	logger    *slog.Logger
	emitEvent func(ctx context.Context, evt Event)
	// secretRefs 返回引用默认 secrets 桶某密钥的用户卷名（装配层注入；nil = 未装配，不做引用拦截）。
	secretRefs func(owner, name string) []string
}

type Event = audit.Input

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

// SetLogger 注入日志器（nil ⇒ 默认）。
func (s *Service) SetLogger(l *slog.Logger) {
	if s == nil {
		return
	}
	s.logger = l
}

// SetSecretReferenceChecker 注入密钥引用检查（返回引用该默认 secret 的用户卷名）。
// nil ⇒ 不拦截（兼容未装配的测试/旧路径）；非 nil 时删除被引用密钥返回 409。
func (s *Service) SetSecretReferenceChecker(fn func(owner, name string) []string) {
	if s == nil {
		return
	}
	s.secretRefs = fn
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
	if s == nil {
		return ""
	}
	if r == nil { // 调用方可能传 nil（测试/诊断路径）；ctx 派生需要非 nil 请求
		return ""
	}
	return authn.ActorFrom(r.Context())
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

// secretReferencesFor 返回引用该默认 secret 的卷名（owner 视图；无检查器/nil 安全）。
func (s *Service) secretReferencesFor(owner, name string) []string {
	if s == nil || s.secretRefs == nil {
		return nil
	}
	return s.secretRefs(owner, name)
}
