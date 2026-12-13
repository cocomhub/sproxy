// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package backupview

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/rootfs"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/storage/capacity"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
	"github.com/cocomhub/sproxy/pkg/volume/trusted"

	"github.com/cocomhub/sproxy/pkg/audit"
)

// Service 是备份 HTTP 面的装配态。
//
// 依赖分两类（都是**窄能力**，不持整个装配根 —— 判据：「`h.` 引用数高 ≠ 高耦合」）：
//   - 卷解析：VolSet / VolumeTenant / VolumeAllowedFor / QuotaScopeFor / PoolOf
//   - 目标写面构造：TrustedWrapOpts / StorageManager / QuotaWaitTimeout / Logger / RecordAudit
type Service struct {
	volSet           *registry.Set
	volumeTenant     func(name, owner string) *storage.Tenant
	volumeAllowedFor func(owner, name string) bool
	quotaScopeFor    func(owner, bucket string) *quota.Scope
	trustedWrapOpts  func() trusted.Options
	storageMgr       *capacity.StorageManager
	quotaWaitTimeout time.Duration
	stagingQuotaFS   func(owner string, fs syncpkg.FS) syncpkg.FS
	logger           *slog.Logger
	recordAudit      func(ctx context.Context, evt Record)
}

type Record = audit.Input

// 文案常量（与装配层同值）。
const (
	msgVolumeNotAllowed = "卷不可用或无权访问"
	msgBadRequest       = "请求体校验失败"
)

// SetDeps 一次性注入依赖（装配层调用；nil 字段 = 未装配）。
func (s *Service) SetDeps(volSet *registry.Set,
	volumeTenant func(name, owner string) *storage.Tenant,
	volumeAllowedFor func(owner, name string) bool,
	quotaScopeFor func(owner, bucket string) *quota.Scope,
	trustedWrapOpts func() trusted.Options,
	storageMgr *capacity.StorageManager,
	stagingQuotaFS func(owner string, fs syncpkg.FS) syncpkg.FS,
	quotaWaitTimeout time.Duration,
	logger *slog.Logger,
	recordAudit func(ctx context.Context, evt Record)) {
	if s == nil {
		return
	}
	s.volSet, s.volumeTenant, s.volumeAllowedFor = volSet, volumeTenant, volumeAllowedFor
	s.quotaScopeFor, s.trustedWrapOpts = quotaScopeFor, trustedWrapOpts
	s.storageMgr, s.stagingQuotaFS, s.quotaWaitTimeout = storageMgr, stagingQuotaFS, quotaWaitTimeout
	s.logger, s.recordAudit = logger, recordAudit
}

// ownerFromRequest 返回请求 ctx 的操作主体（未认证返回 ""）。
func ownerFromRequest(r *http.Request) string { return authn.ActorFrom(r.Context()) }

// normalizeOwner 把空 owner 归一为 anonymous。
func normalizeOwner(owner string) string { return storage.NormalizeOwner(owner) }

// NewRootFS 构造租户根 FS（唯一实现在 pkg/rootfs，装配层原样委托）。
func NewRootFS(root *storage.Root) syncpkg.FS { return rootfs.New(root) }

// Resp 是服务端统一回包形态（与装配层 UploadResponse 同形）。
type Resp struct {
	Success bool   `json:"success"`
	Message string `json:"message,omitempty"`
}

// sendJSON 写出 JSON 响应（唯一实现 internal/httpjson）。
func sendJSON(w http.ResponseWriter, body any, code int) { httpjson.Send(w, code, body) }

// 审计结果取值（与 pkg/audit 同值；本包自持避免占用 pkg/audit 命名空间）。
const (
	AuditResultSuccess = "success"
	AuditResultError   = "error"
)

// --- Deps 函数字段的 nil 安全访问器（判据 22：调用函数字段前必须判 nil）---

func (s *Service) allowed(owner, name string) bool {
	if s == nil || s.volumeAllowedFor == nil {
		return false
	}
	return s.volumeAllowedFor(owner, name)
}

func (s *Service) tenant(name, owner string) *storage.Tenant {
	if s == nil || s.volumeTenant == nil {
		return nil
	}
	return s.volumeTenant(name, owner)
}

func (s *Service) scopeFor(owner, bucket string) *quota.Scope {
	if s == nil || s.quotaScopeFor == nil {
		return nil
	}
	return s.quotaScopeFor(owner, bucket)
}

func (s *Service) wrapOpts() trusted.Options {
	if s == nil || s.trustedWrapOpts == nil {
		return trusted.Options{}
	}
	return s.trustedWrapOpts()
}

// audit 是 recordAudit 的 nil 安全访问器（判据 22：调用函数字段前必须判 nil）。
//
// 此前 `RecordAudit` 直接调 `s.recordAudit(...)` ⇒ 未注入审计 sink（`SetDeps` 的
// `recordAudit == nil`，包文档明确「nil 字段 = 未装配」）时**备份完成即 panic**
// （2026-12-13 由覆盖用例实测命中）。
func (s *Service) audit(ctx context.Context, evt Record) {
	if s == nil || s.recordAudit == nil {
		return
	}
	s.recordAudit(ctx, evt)
}

func (s *Service) stagingFor(owner string, fs syncpkg.FS) syncpkg.FS {
	if s == nil || s.stagingQuotaFS == nil {
		return fs
	}
	return s.stagingQuotaFS(owner, fs)
}
