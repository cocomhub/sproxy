// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package filesmeta

// routes.go 是本域路由的**单一声明点**（Phase 6 / 判据 52）。
// 分类逐字照搬迁移前（判据 32）：PUT 是写面（ClassUser），GET 是只读（ClassReader）。

import (
	"net/http"

	"github.com/cocomhub/sproxy/pkg/server/router"
)

// RoutePrefix 是本域路由组前缀（`/api/files` 下的 meta 子路径）。
const RoutePrefix = "/api/files"

// Routes 返回元数据读写端点。
func (p Service) Routes() []router.Route[http.HandlerFunc] {
	return []router.Route[http.HandlerFunc]{
		{Method: "PUT", Path: "/meta", Server: router.ClassUser, Local: router.ClassTunnel, H: p.HandleUpdateMeta},
		{Method: "GET", Path: "/meta", Server: router.ClassReader, Local: router.ClassTunnel, H: p.HandleGetMeta},
	}
}
