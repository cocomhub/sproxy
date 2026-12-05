// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// backends_wiring.go 是外部后端运维面在**装配根**的接线（实现已下放 pkg/server/backends）。

import (
	"context"
	"net/http"

	"github.com/cocomhub/sproxy/pkg/server/backends"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// ensureBackendsService 惰性构造 backends 服务。
func (h *Handlers) ensureBackendsService() *backends.Service {
	if h.backendsSvc == nil {
		h.backendsSvc = backends.New(backends.Deps{
			VolSet:                       func() *registry.Set { return h.volSet },
			FileService:                  h.fileService,
			EnclosureSealedAt:            h.enclosureSealedAt,
			Owner:                        ownerFromRequest,
			NormalizeOwner:               normalizeOwner,
			CacheInvalidatePresignTarget: h.cacheInvalidatePresignTarget,
			Audit: func(ctx context.Context, action, objectType, object, result, detail string) {
				h.RecordAudit(ctx, AuditEvent{
					Action: action, ObjectType: objectType, Object: object, Result: result, Detail: detail,
				})
			},
		})
	}
	return h.backendsSvc
}

// 三个适配函数（挂在文件域路由表 `routes_files.go`，继承其分组语义）。
func backendsRoute(h *Handlers, w http.ResponseWriter, r *http.Request) {
	h.ensureBackendsService().BackendsHandler(w, r)
}

func backendPresignRoute(h *Handlers, w http.ResponseWriter, r *http.Request) {
	h.ensureBackendsService().PresignHandler(w, r)
}

func backendPresignCompleteRoute(h *Handlers, w http.ResponseWriter, r *http.Request) {
	h.ensureBackendsService().PresignCompleteHandler(w, r)
}
