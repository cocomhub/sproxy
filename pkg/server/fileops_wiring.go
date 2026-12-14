// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"

	"github.com/cocomhub/sproxy/pkg/server/fileops"
)

// ensureFileopsService 懒装配文件操作 HTTP 面（Phase 6：域自带 Routes()）。
// 唯一能力是文件服务惰性访问器 ⇒ 与 `fileService()` 的懒装配一致，两条构造路径都无需额外接线。
func (h *Handlers) ensureFileopsService() *fileops.Service {
	if h.fileopsSvc == nil {
		h.fileopsSvc = fileops.New(fileops.Deps{
			Files:  h.fileService,
			Logger: h.logger,
			Audit: func(ctx context.Context, action, objectType, object, result, detail string) {
				h.RecordAudit(ctx, AuditEvent{Action: action, ObjectType: objectType, Object: object, Result: result, Detail: detail})
			},
		})
	}
	return h.fileopsSvc
}
