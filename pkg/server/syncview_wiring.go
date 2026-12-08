// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"net/http"

	"github.com/cocomhub/sproxy/pkg/server/syncview"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/syncmgr"
)

// syncviewRoute 把「以 syncview.Service 为接收者」的 handler 适配成路由表形态。
func syncviewRoute(fn func(*syncview.Service, http.ResponseWriter, *http.Request)) func(*Handlers, http.ResponseWriter, *http.Request) {
	return func(h *Handlers, w http.ResponseWriter, r *http.Request) {
		fn(h.syncView, w, r)
	}
}

// wireSyncView 把同步任务 HTTP 面的窄能力注入 syncview.Service。
// 装配根在 RegisterRoutes 调用；测试手工构造 `&Handlers{}` 后赋值也须调用（判据 30）。
func (h *Handlers) wireSyncView() {
	if h == nil || h.syncView == nil {
		return
	}
	h.syncView.SetDeps(h.syncMgr, h.conflictIndex, h.tenantFor, h.syncTenantRoot,
		h.quotaBucketFor,
		func(ctx context.Context, owner string, root *storage.Root, rel string) error {
			return (filesMetaPolicy{h: h}).WriteMeta(ctx, owner, root, rel, nil)
		},
		h.logger,
		func(ctx context.Context, evt syncview.Record) {
			h.RecordAudit(ctx, AuditEvent{
				Action: evt.Action, Volume: evt.Volume, ObjectType: evt.ObjectType,
				Object: evt.Object, Result: evt.Result, Detail: evt.Detail,
			})
		})
}

// 让 syncmgr 的导入被使用（Deps 参数类型来自该包）。
var _ = (*syncmgr.Manager)(nil)
