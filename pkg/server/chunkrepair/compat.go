// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package chunkrepair

import (
	"context"
	"net/http"
	"sync/atomic"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/issues"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// msgInvalidRequestBody 是请求体校验失败的统一文案（与装配层同值）。
const msgInvalidRequestBody = "请求体不合法"

// Service 是本域 HTTP 面的装配态（卷集合 + 配置）。
//
// 为什么用字段：两项都在装配期一次写入、之后只读（配置指针随热重载更新），
// 闭包无收益；字段让包内测试可零值构造 &Service{} 再逐项赋值。
type Service struct {
	volSet      *registry.Set
	cfgPtr      *atomic.Pointer[config.Config]
	issueCenter *issues.Center
	// emitEvent 落审计（装配层在构造时注入字段映射；nil ⇒ 不记录）。
	emitEvent func(ctx context.Context, evt Event)
	// ownerOf / normalizeOwnerFn 解析请求归属（装配层注入；nil ⇒ 空串/恒等）。
	ownerOf          func(*http.Request) string
	normalizeOwnerFn func(string) string
}

// Event 是本域的事件形态（装配层映射到 server.AuditEvent 落审计）。
type Event struct {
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
	auditResultDenied  = "denied"
	auditResultError   = "error"
)

// SetIssueCenter 注入事项中心（nil ⇒ 不登记事项）。
func (s *Service) SetIssueCenter(c *issues.Center) {
	if s == nil {
		return
	}
	s.issueCenter = c
}

// SetEventSink 注入审计事件接收器（nil ⇒ 不记录）。
func (s *Service) SetEventSink(fn func(ctx context.Context, evt Event)) {
	if s == nil {
		return
	}
	s.emitEvent = fn
}

// recordAudit 上报一条事件（nil 安全）。
func (s *Service) recordAudit(ctx context.Context, evt Event) {
	if s == nil || s.emitEvent == nil {
		return
	}
	s.emitEvent(ctx, evt)
}

// SetVolSet 注入卷集合（nil ⇒ 相关端点返回 503）。
func (s *Service) SetVolSet(v *registry.Set) {
	if s == nil {
		return
	}
	s.volSet = v
}

// SetConfig 注入配置指针（nil ⇒ 自动修复能力判定恒 false）。
func (s *Service) SetConfig(p *atomic.Pointer[config.Config]) {
	if s == nil {
		return
	}
	s.cfgPtr = p
}

// sendJSON 写出 JSON 响应（唯一实现 internal/httpjson；参数顺序 body→code）。
func sendJSON(w http.ResponseWriter, body any, code int) {
	httpjson.Send(w, code, body)
}

// sendJSONResponse 是本域历史名（等价 sendJSON）。
func sendJSONResponse(w http.ResponseWriter, body any, code int) {
	sendJSON(w, body, code)
}

// SetOwnerResolver 注入归属解析（nil ⇒ 空串/恒等）。
func (s *Service) SetOwnerResolver(ownerOf func(*http.Request) string, normalize func(string) string) {
	if s == nil {
		return
	}
	s.ownerOf = ownerOf
	s.normalizeOwnerFn = normalize
}

// ownerFor 解析请求归属（nil 安全）。
func (s *Service) ownerFor(r *http.Request) string {
	if s == nil || s.ownerOf == nil {
		return ""
	}
	return s.ownerOf(r)
}

// normalizeOwnerFor 归一化 owner（nil 安全 ⇒ 恒等）。
func (s *Service) normalizeOwnerFor(name string) string {
	if s == nil || s.normalizeOwnerFn == nil {
		return name
	}
	return s.normalizeOwnerFn(name)
}
