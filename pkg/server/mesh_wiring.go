// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// mesh_wiring.go 是 mesh 视图（`/api/mesh/status`、`/api/mesh/acl`）在**装配根**的接线。
//
// 实现已下放到 `pkg/server/meshapi`（P2 收尾）；本文件只做三件事：
//  1. 类型别名（迁移期兼容：既有测试/调用点用 `MeshStatus` 等短名）；
//  2. `SetMeshRuntimeInfo` 注入器（运行态快照来自装配层，领域包不得自行探测）；
//  3. 构造 `meshview.Service` 并注册其 `Routes()`。
//
// 别名不是薄封装（纪律 11 禁的是「转发函数」）；类型别名让既有调用点零改动。

import (
	"net/http"

	"github.com/cocomhub/sproxy/pkg/server/meshview"
	"github.com/cocomhub/sproxy/pkg/server/router"
)

type (
	// MeshStatus 是 mesh 视图的聚合状态（配置态 + 运行态）。
	MeshStatus = meshview.MeshStatus
	// MeshFaceStatus 是单面（remote read / remote write …）的状态。
	MeshFaceStatus = meshview.MeshFaceStatus
	// MeshNodeStatus 是单节点状态。
	MeshNodeStatus = meshview.MeshNodeStatus
	// MeshRuntimeInfo 是运行态快照（由装配层注入）。
	MeshRuntimeInfo = meshview.MeshRuntimeInfo
)

// SetMeshRuntimeInfo 注入运行态快照提供者（nil 清除 ⇒ 视图只反映配置态）。
func (h *Handlers) SetMeshRuntimeInfo(fn func() MeshRuntimeInfo) {
	if h == nil {
		return
	}
	h.meshRuntimeInfo = fn
	if h.meshSvc != nil {
		h.meshSvc.SetRuntimeInfo(fn)
	}
}

// ensureMeshService 惰性构造 mesh 视图服务（路由注册期调用；center 类依赖为空也不影响）。
func (h *Handlers) ensureMeshService() *meshview.Service {
	if h.meshSvc == nil {
		svc := meshview.New(meshview.Deps{
			Cfg: func() *Config { return h.cfgPtr.Load() },
			RuntimeInfo: func() MeshRuntimeInfo {
				if h.meshRuntimeInfo == nil {
					return MeshRuntimeInfo{}
				}
				return h.meshRuntimeInfo()
			},
			Owner:          ownerFromRequest,
			NormalizeOwner: normalizeOwner,
		})
		h.meshSvc = svc
	}
	return h.meshSvc
}

// registerMeshRoutes 把 mesh 视图路由注册到两个 mux（R38 数据化路由表）。
func (h *Handlers) registerMeshRoutes(srvMux, localMux *http.ServeMux, wrap func(http.HandlerFunc) http.HandlerFunc) {
	svc := h.ensureMeshService()
	router.Register(srvMux, localMux, meshview.RoutePrefix, svc.Routes(), wrap, h.routeWrapper)
}
