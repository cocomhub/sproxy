// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package ops

// routes.go 声明用量/配额域的只读 HTTP 面（Phase 6：HTTP 面归域；判据 52）。
// 分类逐字照搬迁移前：外部面 ClassReader（只读用户面）、隧道内层 ClassTunnel。

import (
	"net/http"

	"github.com/cocomhub/sproxy/pkg/server/router"
)

// RoutePrefix 是用量/配额域路由组前缀。
const RoutePrefix = "/api"

// Routes 返回本域只读端点。
func (qv *QuotaView) Routes() []router.Route[http.HandlerFunc] {
	return []router.Route[http.HandlerFunc]{
		{Method: "GET", Path: "/quota", Server: router.ClassReader, Local: router.ClassTunnel, H: qv.HandleQuota},
	}
}

// Routes 返回目录用量统计端点（`GET /api/du`）。
func (d *Du) Routes() []router.Route[http.HandlerFunc] {
	return []router.Route[http.HandlerFunc]{
		{Method: "GET", Path: "/du", Server: router.ClassReader, Local: router.ClassTunnel, H: d.HandleDu},
	}
}

// Routes 返回存储/运行时统计端点（`GET /api/stats`）。
func (sv *StatsView) Routes() []router.Route[http.HandlerFunc] {
	return []router.Route[http.HandlerFunc]{
		{Method: "GET", Path: "/stats", Server: router.ClassAuth, Local: router.ClassTunnel, H: sv.HandleStats},
	}
}

// Routes 返回计量报告导出端点（`GET /api/usage/report`）。
func (u *UsageReport) Routes() []router.Route[http.HandlerFunc] {
	return []router.Route[http.HandlerFunc]{
		{Method: "GET", Path: "/usage/report", Server: router.ClassAuth, Local: router.ClassTunnel, H: u.HandleReport},
	}
}
