// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// metaaudit_wiring.go：卷审计面（元数据/孤儿/回收）在装配根的接线；实现在 pkg/server/metaaudit。

import (
	"context"
	"net/http"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/issues"
	"github.com/cocomhub/sproxy/pkg/server/metaaudit"
	"github.com/cocomhub/sproxy/pkg/server/scheduler"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// ensureMetaAuditService 惰性构造卷审计服务。
func (h *Handlers) ensureMetaAuditService() *metaaudit.Service {
	if h.metaAuditSvc == nil {
		h.metaAuditSvc = metaaudit.New(metaaudit.Deps{
			VolSet:             func() *registry.Set { return h.volSet },
			IssueCenter:        func() *issues.Center { return h.issueCenter },
			Scheduler:          func() *scheduler.Scheduler { return h.scheduler },
			Logger:             h.logger,
			Log:                h.log,
			ChunkRepairEnabled: h.chunkMissingAutoRepairEnabled,
			RecordAudit: func(ctx context.Context, action, object, detail string) {
				h.RecordAudit(ctx, AuditEvent{Action: action, ObjectType: "volume", Volume: object,
					Object: object, Result: AuditResultSuccess, Detail: detail})
			},
		})
	}
	return h.metaAuditSvc
}

// 路由适配：挂文件域路由表以继承分组/包装语义（否则 `route not in file group`）。
func metaAuditRoute(h *Handlers, w http.ResponseWriter, r *http.Request) {
	h.ensureMetaAuditService().Handler(w, r)
}
func orphansRoute(h *Handlers, w http.ResponseWriter, r *http.Request) {
	h.ensureMetaAuditService().OrphansHandler(w, r)
}
func strayReclaimRoute(h *Handlers, w http.ResponseWriter, r *http.Request) {
	h.ensureMetaAuditService().StrayReclaimHandler(w, r)
}
func orphanReclaimRoute(h *Handlers, w http.ResponseWriter, r *http.Request) {
	h.ensureMetaAuditService().OrphanReclaimHandler(w, r)
}
func gcRoute(h *Handlers, w http.ResponseWriter, r *http.Request) {
	h.ensureMetaAuditService().GCHandler(w, r)
}

// RegisterMetaAuditTask 注册周期元数据审计（间隔 <=0 / 未装配 ⇒ nil）。
func (h *Handlers) RegisterMetaAuditTask(interval time.Duration) error {
	return h.ensureMetaAuditService().RegisterMetaAuditTask(interval)
}
