// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package credentials

import (
	"context"
	"time"

	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/server/config"
)

// Service 是凭据运维面（AK/SK 管理 + renew）的装配态。
//
// 与同包的 `Store`/`Bootstrap` 分工：那些是**存储与引导**；本 Service 是 **HTTP 运维面**。
// ring/store 是装配期一次写入、之后只读的句柄（字段）；cfg/owner/role 随请求或热重载变化
// （函数类型）。
type Service struct {
	ring  *accesskey.Ring
	store accesskey.CredentialStorer

	cfgFn func() *config.Config
	// emitAudit 落审计（装配层注入字段映射；nil ⇒ 不记录）。
	emitAudit func(ctx context.Context, evt AuditRecord)

	urlSigTTL time.Duration
}

// AuditRecord 是本域的上报记录形态（装配层映射到 server.AuditEvent 落审计）。
type AuditRecord struct {
	Action     string
	Volume     string
	ObjectType string
	Object     string
	Result     string
	Detail     string
}

// 审计结果取值（与 pkg/audit.Result* 同值；R35-c 只禁 Audit* 名）。
const (
	auditResultSuccess = "success"
	auditResultError   = "error"
	auditResultDenied  = "denied"
)

// SetRingStore 注入凭据 Ring 与持久化 store（store 可 nil = 纯内存）。
func (s *Service) SetRingStore(ring *accesskey.Ring, store accesskey.CredentialStorer) {
	if s == nil {
		return
	}
	s.ring, s.store = ring, store
}

// SetConfigGetter 注入配置读取器（nil ⇒ 默认配置）。
func (s *Service) SetConfigGetter(fn func() *config.Config) {
	if s == nil {
		return
	}
	s.cfgFn = fn
}

// SetEventSink 注入审计事件接收器（nil ⇒ 不记录）。
func (s *Service) SetEventSink(fn func(ctx context.Context, evt AuditRecord)) {
	if s == nil {
		return
	}
	s.emitAudit = fn
}

// SetURLSigTTL 注入 URL 票 TTL 上限（0 ⇒ 用配置或默认 1h）。
func (s *Service) SetURLSigTTL(ttl time.Duration) {
	if s == nil {
		return
	}
	s.urlSigTTL = ttl
}

// cfg 返回当前配置（nil 安全 ⇒ 默认配置）。
func (s *Service) cfg() *config.Config {
	if s == nil || s.cfgFn == nil {
		return config.Default()
	}
	if c := s.cfgFn(); c != nil {
		return c
	}
	return config.Default()
}

// recordAudit 上报一条事件（nil 安全）。
func (s *Service) recordAudit(ctx context.Context, evt AuditRecord) {
	if s == nil || s.emitAudit == nil {
		return
	}
	s.emitAudit(ctx, evt)
}

const (
	// msgBadRequest / msgInvalidRequestBody / msgNotFound 是本域回包文案（与装配层同值）。
	msgBadRequest         = "请求体校验失败"
	msgInvalidRequestBody = "请求体不合法"
	msgNotFound           = "未找到"
	// msgCredRingMissing 是「凭据环未装配」文案。
	msgCredRingMissing = "凭据环未装配"
)

// NewForTest 构造只注入 Ring 的 Service（**仅供测试**：跨包测试需要与生产同源的
// 实例但不该触及私有字段；名字已声明用途）。
func NewForTest(ring *accesskey.Ring) *Service {
	return &Service{ring: ring}
}
