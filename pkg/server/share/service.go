// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package share

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/server/sourceview"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// Service 是分享 HTTP 面的装配态（管理端点 + 公网分发端点）。
//
// 与同包的 `Store` 分工：`Store` 是**分享记录存储**（含持久化/过期/计数/撤销），
// Service 是 **HTTP 面 + 源解析**。依赖都是窄能力（解析器由装配层注入）。
type Service struct {
	store StoreIface

	tenantFor          func(owner string) *storage.Tenant
	resolveOwnerSource func(ctx context.Context, owner, rel, hint string) (*sourceview.Source, bool)
	volSet             func() *registry.Set
	fileService        *files.Service
	logger             *slog.Logger
	recordAudit        func(ctx context.Context, evt Record)
	emitEvent          func(ctx context.Context, owner, rel, kind string, size int64)
}

// SetDeps 一次性注入依赖（nil 字段 = 未装配）。
func (s *Service) SetDeps(store StoreIface,
	tenantFor func(string) *storage.Tenant,
	resolveOwnerSource func(context.Context, string, string, string) (*sourceview.Source, bool),
	volSet func() *registry.Set,
	fileService *files.Service,
	logger *slog.Logger,
	recordAudit func(context.Context, Record),
	emitEvent func(context.Context, string, string, string, int64)) {
	if s == nil {
		return
	}
	s.store = store
	s.tenantFor, s.resolveOwnerSource, s.volSet = tenantFor, resolveOwnerSource, volSet
	s.fileService, s.logger, s.recordAudit, s.emitEvent = fileService, logger, recordAudit, emitEvent
}

// fileSvc 返回文件服务（nil 安全访问器，判据 16）。分享面的下载计量经它转发：
// 本域不持有 metrics，口径实现只有一份（pkg/files 的 recordDownloadSuccess 同源），
// 避免「分享面复制一份计量顺序/标签」而与主链漂移。
func (s *Service) fileSvc() *files.Service {
	if s == nil {
		return nil
	}
	return s.fileService
}

// --- nil 安全访问器（判据 16）---

func (s *Service) shares() StoreIface {
	if s == nil {
		return nil
	}
	return s.store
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

func (s *Service) audit(ctx context.Context, evt Record) {
	if s == nil || s.recordAudit == nil {
		return
	}
	s.recordAudit(ctx, evt)
}

// sendJSON 写出 JSON 响应（唯一实现 internal/httpjson；参数顺序 body→code）。
func sendJSON(w http.ResponseWriter, body any, code int) { httpjson.Send(w, code, body) }

// resp 是本面统一回包形态（与装配层 UploadResponse 同形）。
type resp struct {
	Success bool   `json:"success"`
	Message string `json:"message,omitempty"`
}

// 文案常量（与装配层同值）。
const (
	msgBadRequest         = "请求体校验失败"
	errMsgInvalidFilename = "文件名不合法"
	errMsgInvalidPath     = "路径不合法"
)

// Record 是本域上报记录（装配层映射到 server.AuditEvent 落审计）。
type Record struct {
	Action, Volume, ObjectType, Object, Result, Detail string
}

// ResultSuccess / msgFileNotFound 是与装配层同值的常量。
const (
	ResultSuccess      = "success"
	errMsgFileNotFound = "文件不存在"
)

// msgShareInvalid 是分享链接无效/过期的文案。
const msgShareInvalid = "分享链接无效或已过期"
