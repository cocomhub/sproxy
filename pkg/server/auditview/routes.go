// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package auditview

// routes.go 是本域路由的**单一声明点**（Phase 6 / 判据 52）。
// 三个端点横跨 /api/audit 与 /api/audit/cold/seg，故用空前缀 + 绝对 Path（与 routes_ops.go 同法）。
// 分类逐字照搬迁移前：外部面 ClassAuth（SproxySig 验签即可）、隧道内层 ClassTunnel。

import (
	"net/http"

	"github.com/cocomhub/sproxy/pkg/server/router"
)

// RoutePrefix 是本域路由组前缀（空前缀：路径本身已是绝对路径）。
const RoutePrefix = ""

// Routes 返回审计读面的全部端点。
func (s *Service) Routes() []router.Route[http.HandlerFunc] {
	return []router.Route[http.HandlerFunc]{
		{Method: "GET", Path: "/api/audit", Server: router.ClassAuth, Local: router.ClassTunnel, H: s.HandleList},
		{Method: "GET", Path: "/api/audit/export", Server: router.ClassAuth, Local: router.ClassTunnel, H: s.HandleExport},
		{Method: "GET", Path: "/api/audit/cold/seg", Server: router.ClassAuth, Local: router.ClassTunnel, H: s.HandleColdSegment},
	}
}
