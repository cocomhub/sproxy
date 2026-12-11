// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package versioning 是**文件版本管理**的 HTTP 面（列表 / 恢复 / 删除 / 周期 GC）。
//
// 与 `pkg/files` 的 `VersionEntry`/`VersionLocation` 分工：那些是**版本存储原语**
// （读写版本目录），本包是 **API 编排 + 配额/锁/审计/事件**。依赖以窄能力注入
// （不持整个装配根 —— 判据：「`h.` 引用数高 ≠ 高耦合」）。
package versioning

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/sourceview"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// Service 是版本管理 HTTP 面的装配态。
type Service struct {
	fileService         *files.Service
	tenantFor           func(owner string) *storage.Tenant
	resolveOwnerSource  func(ctx context.Context, owner, rel, hint string) (*sourceview.Source, bool)
	checksumStoreFor    func(ctx context.Context, owner, vol string) (ChecksumStore, bool)
	quotaScopeFor       func(owner, bucket string) *quota.Scope
	volumePoolForTenant func(tnt *storage.Tenant) *quota.Pool
	cfg                 func() *config.Config
	globalRoot          *storage.Root
	writeMeta           func(ctx context.Context, owner string, root *storage.Root, rel string) error
	lockFile            func(owner, rel string) (func(), bool)
	crossCopy           func(ctx context.Context, srcRoot, dstRoot *storage.Root, srcRel, dstRel string) (int64, error)
	fileChecksum        func(root *storage.Root, rel string) (string, error)
	defaultVolumeAllows func(owner string) bool
	locateFile          func(owner, rel string) (volume.Resolution, bool)
	versionEvent        func(ctx context.Context, kind, owner, rel string, size int64)
	logger              *slog.Logger
	recordAudit         func(ctx context.Context, evt Record)
}

// Record 是本域上报记录（装配层映射到 server.AuditEvent 落审计；R35-c 不占 pkg/audit）。
type Record struct {
	Action, Volume, ObjectType, Object, Result, Detail string
}

// ChecksumStore 是版本恢复后回填摘要所需的最小能力。
type ChecksumStore interface {
	Get(key string) (string, bool)
	Set(key, sum string)
	Delete(key string)
}

// SetDeps 一次性注入依赖（nil 字段 = 未装配）。
func (s *Service) SetDeps(fs *files.Service,
	tenantFor func(string) *storage.Tenant,
	resolveOwnerSource func(context.Context, string, string, string) (*sourceview.Source, bool),
	checksumStoreFor func(context.Context, string, string) (ChecksumStore, bool),
	quotaScopeFor func(string, string) *quota.Scope,
	volumePoolForTenant func(*storage.Tenant) *quota.Pool,
	cfg func() *config.Config,
	globalRoot *storage.Root,
	versionEvent func(context.Context, string, string, string, int64),
	writeMeta func(ctx context.Context, owner string, root *storage.Root, rel string) error,
	lockFile func(owner, rel string) (func(), bool),
	crossCopy func(context.Context, *storage.Root, *storage.Root, string, string) (int64, error),
	fileChecksum func(*storage.Root, string) (string, error),
	defaultVolumeAllows func(string) bool,
	locateFile func(owner, rel string) (volume.Resolution, bool),
	logger *slog.Logger,
	recordAudit func(context.Context, Record)) {
	if s == nil {
		return
	}
	s.fileService, s.tenantFor = fs, tenantFor
	s.resolveOwnerSource, s.checksumStoreFor = resolveOwnerSource, checksumStoreFor
	s.quotaScopeFor, s.volumePoolForTenant = quotaScopeFor, volumePoolForTenant
	s.cfg, s.globalRoot = cfg, globalRoot
	s.versionEvent, s.writeMeta, s.defaultVolumeAllows = versionEvent, writeMeta, defaultVolumeAllows
	s.lockFile, s.crossCopy, s.fileChecksum = lockFile, crossCopy, fileChecksum
	s.locateFile = locateFile
	s.logger, s.recordAudit = logger, recordAudit
}

// --- nil 安全访问器（判据 16）---

func (s *Service) audit(ctx context.Context, evt Record) {
	if s == nil || s.recordAudit == nil {
		return
	}
	s.recordAudit(ctx, evt)
}

func (s *Service) tenant(owner string) *storage.Tenant {
	if s == nil || s.tenantFor == nil {
		return nil
	}
	return s.tenantFor(owner)
}

func (s *Service) locateSource(ctx context.Context, owner, rel, hint string) (*sourceview.Source, bool) {
	if s == nil || s.resolveOwnerSource == nil {
		return nil, false
	}
	return s.resolveOwnerSource(ctx, owner, rel, hint)
}

func (s *Service) emitVersionEvent(ctx context.Context, kind, owner, rel string, size int64) {
	if s == nil || s.versionEvent == nil {
		return
	}
	s.versionEvent(ctx, kind, owner, rel, size)
}

func (s *Service) cfgOrDefault() *config.Config {
	if s == nil || s.cfg == nil {
		return config.Default()
	}
	if c := s.cfg(); c != nil {
		return c
	}
	return config.Default()
}

func (s *Service) scopeFor(owner, bucket string) *quota.Scope {
	if s == nil || s.quotaScopeFor == nil {
		return nil
	}
	return s.quotaScopeFor(owner, bucket)
}

func (s *Service) checksums(ctx context.Context, owner, vol string) (ChecksumStore, bool) {
	if s == nil || s.checksumStoreFor == nil {
		return nil, false
	}
	return s.checksumStoreFor(ctx, owner, vol)
}

// sendJSON 写出 JSON 响应（唯一实现 internal/httpjson；参数顺序 body→code）。
func sendJSON(w http.ResponseWriter, body any, code int) { httpjson.Send(w, code, body) }

// resp 是本面统一回包形态（与装配层 UploadResponse 同形）。
type resp struct {
	Success  bool   `json:"success"`
	Message  string `json:"message,omitempty"`
	Checksum string `json:"checksum,omitempty"`
}

// 文案常量（与装配层同值）。
const (
	msgInvalidFilename    = "文件名不合法"
	msgVersioningDisabled = "版本管理未启用"
	msgFileNotFound       = "文件不存在"
	msgInvalidPath        = "路径不合法"
)

// allowsDefaultVolume 报告 owner 是否可用默认卷（nil 安全）。
func (s *Service) allowsDefaultVolume(owner string) bool {
	if s == nil || s.defaultVolumeAllows == nil {
		return true
	}
	return s.defaultVolumeAllows(owner)
}

// 审计结果取值（与 pkg/audit 同值）。
const (
	ResultSuccess = "success"
	ResultError   = "error"
	ResultDenied  = "denied"
)

// msgVersionFileMissing 是「版本文件缺失」文案。
const msgVersionFileMissing = "版本文件缺失"

// msgStorageQuotaExceeded 是配额不足文案（与装配层同值）。
const msgStorageQuotaExceeded = "存储配额不足"

// poolForTenant 取目标卷容量池（nil 安全）。
func (s *Service) poolForTenant(tnt *storage.Tenant) *quota.Pool {
	if s == nil || s.volumePoolForTenant == nil || tnt == nil {
		return nil
	}
	return s.volumePoolForTenant(tnt)
}

// msgVersionServiceUnavailable 是「版本服务未装配」文案（与「未启用」区分）。
const msgVersionServiceUnavailable = "版本服务未装配"

// --- nil 安全访问器（判据 16 / 39：搬域后零值 Service 也必须安全）---

// files 返回文件服务（未注入 ⇒ nil，调用方回 503）。
func (s *Service) files() *files.Service {
	if s == nil {
		return nil
	}
	return s.fileService
}

// log 返回日志器（未注入 ⇒ 默认）。
func (s *Service) log() *slog.Logger {
	if s == nil || s.logger == nil {
		return slog.Default()
	}
	return s.logger
}
