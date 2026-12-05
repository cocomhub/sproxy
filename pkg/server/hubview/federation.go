// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package hubview

// federation_services.go 是跨 hub 服务发现（roadmap P2 mesh 集群化 F1）：
//   - GET /api/hub/federation/services：本 hub 节点宣告的服务（对端拉取）。
//   - /api/hub/services 聚合联邦候选服务（mergeFederationServices）。

import (
	"net/http"

	"github.com/cocomhub/sproxy/internal/httpjson"
)

// FederationServicesHandler 返回本 hub 节点宣告的服务（联邦对端拉取）。
func (s *Service) FederationServicesHandler(w http.ResponseWriter, r *http.Request) {
	if s.routeTable() == nil {
		http.Error(w, errMsgHubNotEnabled, http.StatusNotFound)
		return
	}
	mesh := s.mesh(r)
	type fedSvcResp struct {
		Node string `json:"node"`
		Mesh string `json:"mesh,omitempty"`
		Name string `json:"name"`
		Addr string `json:"addr"`
	}
	resp := make([]fedSvcResp, 0)
	for _, ns := range s.routeTable().ListServices(mesh) {
		resp = append(resp, fedSvcResp{
			Node: string(ns.Node), Mesh: mesh, Name: ns.Service.Name, Addr: ns.Service.Addr,
		})
	}
	httpjson.SendOpt(w, http.StatusOK, resp, httpjson.Opt{Logger: s.logger(), Handler: "FederationServicesHandler", Msg: errMsgJSONEncode})
}
