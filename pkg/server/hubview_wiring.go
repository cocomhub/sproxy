// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// hubview_wiring.go 是 hub 视图面在**装配根**的接线。
// 实现已下放到 `pkg/server/hubview`（P3）；依赖用**闭包**取值 ⇒ DHT / 联邦客户端
// 即使在 `RegisterRoutes` 之后注入也能生效（无需 Set* 转发）。

import (
	"net/http"

	"github.com/cocomhub/sproxy/pkg/server/hubview"
	"github.com/cocomhub/sproxy/pkg/tunnel/hub"
)

// ensureHubViewService 惰性构造 hub 视图服务。
func (h *Handlers) ensureHubViewService() *hubview.Service {
	if h.hubViewSvc == nil {
		h.hubViewSvc = hubview.New(hubview.Deps{
			RouteTable: func() *hub.MeshRouteTable { return h.routeTable },
			DHT:        func() hub.DHT { return h.dht },
			FedClient:  func() *hub.FederationClient { return h.fedClient },
			Mesh:       meshFromRequest,
			Logger:     h.logger,
		})
	}
	return h.hubViewSvc
}

// 以下 6 个适配函数把 hub 视图接进既有注册点（`routes_setup.go`）。
// 不是薄封装（纪律 11）：它们做「惰性构造服务 → 委派域方法」的适配。
func hubNodesRoute(h *Handlers, w http.ResponseWriter, r *http.Request) {
	h.ensureHubViewService().NodesHandler(w, r)
}

func hubRemoveNodeRoute(h *Handlers, w http.ResponseWriter, r *http.Request) {
	h.ensureHubViewService().RemoveNodeHandler(w, r)
}

func hubStatsRoute(h *Handlers, w http.ResponseWriter, r *http.Request) {
	h.ensureHubViewService().StatsHandler(w, r)
}

func hubServicesRoute(h *Handlers, w http.ResponseWriter, r *http.Request) {
	h.ensureHubViewService().ServicesHandler(w, r)
}

func hubFederationNodesRoute(h *Handlers, w http.ResponseWriter, r *http.Request) {
	h.ensureHubViewService().FederationNodesHandler(w, r)
}

func hubFederationServicesRoute(h *Handlers, w http.ResponseWriter, r *http.Request) {
	h.ensureHubViewService().FederationServicesHandler(w, r)
}

// SetDHT 注入节点发现表（DHT）。nil 清除（恢复不合并 DHT 候选）。
//
// **装配器留在装配根**：它写的是 `Handlers.dht`（装配顺序由 `cmd/sproxy` 决定）；
// `hubview` 通过 `Deps.DHT` 闭包读取，因此这里不需要通知服务实例。
func (h *Handlers) SetDHT(dht hub.DHT) {
	if h == nil {
		return
	}
	h.dht = dht
}
