// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package notify

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/cocomhub/sproxy/pkg/server/config"
)

// Service 是通知中心的 HTTP 面装配态（中心 + 配置 + 审计 + 日志）。
//
// 为什么用字段而非闭包：4 项装配态，装配期一次写入、之后只读（配置指针随热重载）。
type Service struct {
	center    *NotifyCenter
	cfgPtr    cfgGetter
	logger    *slog.Logger
	emitEvent func(ctx context.Context, evt Record)
}

// cfgGetter 返回当前配置（装配层注入；nil ⇒ 空配置）。
type cfgGetter func() *config.Config

// Record 是本域的上报记录形态（装配层映射到 server.AuditEvent 落审计）。
type Record struct {
	Action     string
	Volume     string
	ObjectType string
	Object     string
	Result     string
	Detail     string
}

// 审计结果取值（与 pkg/audit.Result* 同值；包内自带避免跨域字面量）。
const (
	auditResultSuccess = "success"
	auditResultError   = "error"
)

// SetCenter 注入通知中心（nil ⇒ 相关端点返回 400）。
func (s *Service) SetCenter(c *NotifyCenter) {
	if s == nil {
		return
	}
	s.center = c
}

// SetConfigGetter 注入配置读取器（nil ⇒ 空配置）。
func (s *Service) SetConfigGetter(g cfgGetter) {
	if s == nil {
		return
	}
	s.cfgPtr = g
}

// SetLogger 注入日志器（nil ⇒ 默认）。
func (s *Service) SetLogger(l *slog.Logger) {
	if s == nil {
		return
	}
	s.logger = l
}

// SetEventSink 注入审计事件接收器（nil ⇒ 不记录）。
func (s *Service) SetEventSink(fn func(ctx context.Context, evt Record)) {
	if s == nil {
		return
	}
	s.emitEvent = fn
}

// cfg 返回当前配置（nil 安全）。
func (s *Service) cfg() *config.Config {
	if s == nil || s.cfgPtr == nil {
		return config.Default()
	}
	if c := s.cfgPtr(); c != nil {
		return c
	}
	return config.Default()
}

// loggerOrDefault 返回日志器（nil 安全）。
func (s *Service) loggerOrDefault() *slog.Logger {
	if s == nil || s.logger == nil {
		return slog.Default()
	}
	return s.logger
}

// recordAudit 上报一条事件（nil 安全）。
func (s *Service) recordAudit(ctx context.Context, evt Record) {
	if s == nil || s.emitEvent == nil {
		return
	}
	s.emitEvent(ctx, evt)
}

// Endpoints 返回本包 HTTP 面的端点集合（装配层用它填 Routes）。
func (s *Service) Endpoints() Endpoints {
	return Endpoints{
		History: s.NotifyHistoryHandler,
		Test:    s.NotifyTestHandler,
		Feed:    s.NotifyFeedHandler,
	}
}

var _ http.HandlerFunc = (*Service)(nil).NotifyHistoryHandler
