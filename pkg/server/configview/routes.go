// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package configview

// routes.go 是本域路由的**单一声明点**（Phase 6 / 判据 52）。
// 分类逐字照搬迁移前：GET/PUT /api/config 均为 ClassAuth（SproxySig 验签），隧道内层 ClassTunnel。

import (
	"net/http"

	"github.com/cocomhub/sproxy/pkg/server/router"
)

// RoutePrefix 是本域路由组前缀。
const RoutePrefix = "/api"

// Routes 返回运行时配置读写端点。
func (s *Service) Routes() []router.Route[http.HandlerFunc] {
	return []router.Route[http.HandlerFunc]{
		{Method: "GET", Path: "/config", Server: router.ClassAuth, Local: router.ClassTunnel, H: s.HandleGet},
		{Method: "PUT", Path: "/config", Server: router.ClassAuth, Local: router.ClassTunnel, H: s.HandleUpdate, Mutating: true},
	}
}
