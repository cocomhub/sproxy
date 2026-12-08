// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"

	"github.com/cocomhub/sproxy/pkg/server/share"
	"github.com/cocomhub/sproxy/pkg/server/sourceview"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// wireShare 把分享 HTTP 面的窄能力注入 share.Service。
// 装配根在 RegisterRoutes 调用；测试手工构造 `&Handlers{}` 后赋值也须调用（判据 30）。
func (h *Handlers) wireShare() {
	if h == nil || h.shareSvc == nil {
		return
	}
	h.shareSvc.SetDeps(h.shareStore, h.tenantFor,
		func(ctx context.Context, owner, rel, hint string) (*sourceview.Source, bool) {
			return h.resolveOwnerSource(ctx, owner, rel, hint)
		},
		func() *registry.Set { return h.volSet }, h.fileService(), h.logger,
		func(ctx context.Context, evt share.Record) {
			h.RecordAudit(ctx, AuditEvent{
				Action: evt.Action, Volume: evt.Volume, ObjectType: evt.ObjectType,
				Object: evt.Object, Result: evt.Result, Detail: evt.Detail,
			})
		},
		func(ctx context.Context, owner, rel, kind string, size int64) {
			if h.eventBus() != nil {
				h.eventBus().OnFileEvent(kind, owner, rel, size)
			}
		})
}

var _ = (*storage.Tenant)(nil)
