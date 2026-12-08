// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package syncview

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/syncmgr"
)

// Service 是同步任务 HTTP 面的装配态。
//
// 依赖都是**窄能力**：任务/冲突两个管理器 + 租户解析 + 配额解析 + 审计/日志。
// `Handlers` 上的 `SyncTenantResolver`/`SyncTenantList`/`Volumes` 等能力面**留在装配根**
// （它们是 `syncmgr` 的装配输入，不是本面的 HTTP 逻辑）。
type Service struct {
	syncMgr       *syncmgr.Manager
	conflictIndex *syncmgr.ConflictIndex

	tenantFor      func(owner string) *storage.Tenant
	syncTenantRoot func(owner string) (userRootAbs, persistDirAbs string, ok bool)
	quotaBucketFor func(owner, rel string) *quota.Scope

	// writeMeta 落 meta sidecar（装配层注入 filesMetaPolicy —— 本包不反向依赖装配根）。
	writeMeta   func(ctx context.Context, owner string, root *storage.Root, rel string) error
	logger      *slog.Logger
	recordAudit func(ctx context.Context, evt Record)
}

// Record 是本域上报记录（装配层映射到 server.AuditEvent 落审计）。
type Record struct {
	Action, Volume, ObjectType, Object, Result, Detail string
}

// SetDeps 一次性注入依赖（nil 字段 = 未装配 ⇒ 回「未配置」）。
func (s *Service) SetDeps(mgr *syncmgr.Manager, index *syncmgr.ConflictIndex,
	tenantFor func(string) *storage.Tenant,
	syncTenantRoot func(string) (string, string, bool),
	quotaBucketFor func(string, string) *quota.Scope,
	writeMeta func(ctx context.Context, owner string, root *storage.Root, rel string) error,
	logger *slog.Logger,
	recordAudit func(ctx context.Context, evt Record)) {
	if s == nil {
		return
	}
	s.syncMgr, s.conflictIndex = mgr, index
	s.tenantFor, s.syncTenantRoot, s.quotaBucketFor = tenantFor, syncTenantRoot, quotaBucketFor
	s.writeMeta, s.logger, s.recordAudit = writeMeta, logger, recordAudit
}

// --- nil 安全访问器（判据 16：接收者 + Deps 字段两层）---

func (s *Service) mgr() *syncmgr.Manager {
	if s == nil {
		return nil
	}
	return s.syncMgr
}

func (s *Service) conflicts() *syncmgr.ConflictIndex {
	if s == nil {
		return nil
	}
	return s.conflictIndex
}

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

func (s *Service) tenantRoot(owner string) (string, string, bool) {
	if s == nil || s.syncTenantRoot == nil {
		return "", "", false
	}
	return s.syncTenantRoot(owner)
}

// 文案常量（与装配层同值）。
const (
	msgInvalidRequestBody = "请求体不合法"
	msgSyncNotConfigured  = "sync not configured"
	msgSyncConflictsOff   = "冲突功能未配置"
	msgBadRequest         = "请求体校验失败"
)

// sendJSONResponse 写出 JSON 响应（唯一实现 internal/httpjson；参数顺序 body→code）。
func sendJSONResponse(w http.ResponseWriter, body any, code int) { httpjson.Send(w, code, body) }

// UploadResponse 是本面统一回包形态（与装配层同形）。
type UploadResponse struct {
	Success bool   `json:"success"`
	Message string `json:"message,omitempty"`
}

// resultSuccess 是审计成功结果（与 pkg/audit 同值）。
const resultSuccess = "success"

// NotConfigured 是任务面未装配时的响应。
//
// ★ 文案必须是**原实现的英文字面量**（`{"error": "sync not configured"}`）：
// Web UI 把该文案直接透传，改成中文会让英文模式出现中文（UI E2E `TestV2I18n_*` 抓）。
func (s *Service) NotConfigured(w http.ResponseWriter) {
	sendJSONResponse(w, map[string]string{"error": msgSyncNotConfigured}, http.StatusBadRequest)
}
