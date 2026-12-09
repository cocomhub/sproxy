// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package volumeexport 是**卷备份/导出/导入**的 HTTP 面（tar 流）。
//
// 导出：`GET /api/volumes/export?volume=<name>` → `application/x-tar`，逐文件流式写
// `user/<rel>` + 末尾 `manifest.json`（路径 + SHA-256 + size + mtime + 台账交叉校验）。
// 导入：`POST /api/volumes/import?volume=<name>[&overwrite=true]` → 逐条目解包并复用
// 既有写路径（路径校验 + 配额 + 写后 checksum 登记）。
package volumeexport

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// Service 是卷导出/导入 HTTP 面的装配态。
type Service struct {
	volSet           func() *registry.Set
	volumeTenant     func(name, owner string) *storage.Tenant
	tenantFor        func(owner string) *storage.Tenant
	fileService      func() *files.Service
	checksumStoreFor func(owner string) ChecksumStore
	localFileExists  func(volName, owner, rel string) (bool, error)
	fileChecksum     func(root *storage.Root, rel string) (string, error)
	logger           *slog.Logger
	recordAudit      func(ctx context.Context, evt Record)
}

// ChecksumStore 是导出时交叉校验用的只读摘要能力（pkg/checksum 的实现满足）。
type ChecksumStore interface {
	Get(key string) (string, bool)
}

// Record 是本域上报记录（装配层映射到 server.AuditEvent 落审计）。
type Record struct {
	Action, Volume, ObjectType, Object, Result, Detail string
}

// SetDeps 一次性注入依赖（nil 字段 = 未装配）。
func (s *Service) SetDeps(volSet func() *registry.Set,
	volumeTenant func(name, owner string) *storage.Tenant,
	tenantFor func(owner string) *storage.Tenant,
	fileService func() *files.Service,
	checksumStoreFor func(owner string) ChecksumStore,
	localFileExists func(volName, owner, rel string) (bool, error),
	fileChecksum func(root *storage.Root, rel string) (string, error),
	logger *slog.Logger,
	recordAudit func(context.Context, Record)) {
	if s == nil {
		return
	}
	s.volSet, s.volumeTenant, s.tenantFor = volSet, volumeTenant, tenantFor
	s.fileService, s.checksumStoreFor = fileService, checksumStoreFor
	s.localFileExists, s.fileChecksum = localFileExists, fileChecksum
	s.logger, s.recordAudit = logger, recordAudit
}

// --- nil 安全访问器（判据 16）---

func (s *Service) set() *registry.Set {
	if s == nil || s.volSet == nil {
		return nil
	}
	return s.volSet()
}

func (s *Service) tenant(name, owner string) *storage.Tenant {
	if s == nil || s.volumeTenant == nil {
		return nil
	}
	return s.volumeTenant(name, owner)
}

func (s *Service) ownerTenant(owner string) *storage.Tenant {
	if s == nil || s.tenantFor == nil {
		return nil
	}
	return s.tenantFor(owner)
}

func (s *Service) files() *files.Service {
	if s == nil || s.fileService == nil {
		return nil
	}
	return s.fileService()
}

func (s *Service) checksums(owner string) ChecksumStore {
	if s == nil || s.checksumStoreFor == nil {
		return nil
	}
	return s.checksumStoreFor(owner)
}

func (s *Service) audit(ctx context.Context, evt Record) {
	if s == nil || s.recordAudit == nil {
		return
	}
	s.recordAudit(ctx, evt)
}

// sendJSON 写出 JSON 响应（唯一实现 internal/httpjson；参数顺序 body→code）。
func sendJSON(w http.ResponseWriter, body any, code int) { httpjson.Send(w, code, body) }

// msgVolumeNotAllowed 是「卷不可用或无权」文案（与装配层同值）。
const msgVolumeNotAllowed = "卷不可用或无权访问"

// resp 是本面统一回包形态（与装配层 UploadResponse 同形）。
type resp struct {
	Success bool   `json:"success"`
	Message string `json:"message,omitempty"`
}

// 审计结果取值（与 pkg/audit 同值）。
const (
	ResultSuccess = "success"
	ResultError   = "error"
)

// errNotWired 表示能力未注入。
var errNotWired = errors.New("volumeexport: 能力未注入")

// ledgerGetVolume 按卷维度读台账（vol 空 / 实现不支持卷维度 ⇒ 回落 Get）。
func ledgerGetVolume(ledger ChecksumStore, vol, rel string) (string, bool) {
	if vol != "" {
		if v, ok := ledger.(volumeKeyedGetter); ok {
			return v.GetInVolume(vol, rel)
		}
	}
	return ledger.Get(rel)
}

// volumeKeyedGetter 是「按卷维度读摘要」的可选能力。
type volumeKeyedGetter interface {
	GetInVolume(vol, rel string) (string, bool)
}

// msgExportUnavailable 是「导出功能未装配」文案。
const msgExportUnavailable = "卷导出功能未装配"

// checksumOf 计算文件摘要（能力未注入 ⇒ 显式报错，**绝不**静默返回空摘要）。
func (s *Service) checksumOf(root *storage.Root, rel string) (string, error) {
	if s == nil || s.fileChecksum == nil {
		return "", errNotWired
	}
	return s.fileChecksum(root, rel)
}
