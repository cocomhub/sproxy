// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package archive

// routes.go 是本域路由的**单一声明点**（Phase 6 / 判据 52）。
// 分类逐字照搬迁移前：POST /api/archive 是写面（ClassUser），GET /api/archive-dir 只读（ClassReader）。

import (
	"net/http"

	"github.com/cocomhub/sproxy/pkg/server/router"
)

// RoutePrefix 是本域路由组前缀。
const RoutePrefix = "/api"

// Routes 返回归档打包端点。
func (s *Service) Routes() []router.Route[http.HandlerFunc] {
	return []router.Route[http.HandlerFunc]{
		{Method: "POST", Path: "/archive", Server: router.ClassUser, Local: router.ClassTunnel, H: s.HandleArchive},
		{Method: "GET", Path: "/archive-dir", Server: router.ClassReader, Local: router.ClassTunnel, H: s.HandleArchiveDir},
	}
}
