// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// routes_public.go 是 `RegisterRoutes` 的**公开端点**段（单 mux 或非文件域路由）。
//
// 与 `routes_dataplane.go` 的分界：那里是「文件域/运维域/... 的**双 mux 表驱动注册**」，
// 这里是「**逐条手写**的单 mux 端点」——健康检查、/metrics、/tunnel、DAV、S3、Web UI。
// 两者都用 `router.Register` 的表驱动形态，但后者的分类与包装器各不相同（public / auth /
// 裸注册 / 协议子树），逐条写比造一张表更清楚。
//
// 顺序约束：
//   - `/metrics` 必须在 `registerPprofRoutes` 之前（pprof 的注释依赖 /metrics 已注册）；
//   - `/tunnel` 必须在文件域路由之后（`h.tunnelHandler` 由 `buildTunnelHandlers` 装配，
//     那一步在 routes_dataplane.go 内完成）。
//
// 行为锁：`routes_golden_test.go` 的运行期探测覆盖本文件注册的所有 srvMux 路由。

import (
	"io/fs"
	"log/slog"
	"net/http"

	"github.com/cocomhub/sproxy/pkg/server/health"
	"github.com/cocomhub/sproxy/pkg/server/router"
	"github.com/cocomhub/sproxy/web"
)

// registerPublicRoutes 注册公开端点（健康检查 / metrics / 隧道 / DAV / S3 / Web UI）。
func registerPublicRoutes(h *Handlers, srvMux, localMux *http.ServeMux, cfg *Config, log *slog.Logger) {
	_ = log

	// 公开探针与基础端点（/livez、/readyz、/healthz、/version、/）：单一声明点是
	// `pkg/server/health`（Phase 6 归域；仅 srvMux，Local = ClassNone）。
	router.Register(srvMux, localMux, health.RoutePrefix, h.healthSvc().Routes(),
		bindHandler, h.routeWrapper)
	srvMux.Handle("GET /metrics", h.MetricsAuth(http.HandlerFunc(h.MetricsHandler)))
	// 隧道内层（localMux）裸注册 /metrics：隧道加密 + SproxySig 已提供认证，使
	// `sclient perf metrics`（默认走传统隧道）可用。
	localMux.HandleFunc("GET /metrics", h.MetricsHandler)
	// 受认证保护 /debug/pprof（roadmap 6.3 P2 内存观测）：DebugPprofEnabled
	// 显式开关默认关；开启才挂载（关闭 = 404 零回归），且经 authMiddleware。
	h.registerPprofRoutes(srvMux, localMux)
	// /tunnel 走 authMiddleware：SproxySig 验签成功后按 AK 查 SK 派生隧道密钥
	// （SetTunnelKey 放入 ctx），隧道 handler 用 ctx 密钥解密 metadata/body、加密响应。
	// 未验签的请求 401；隧道内层 localMux 请求（解密后转发）由隧道加密本身提供认证。
	srvMux.Handle("POST /tunnel", h.authMiddleware(http.HandlerFunc(h.tunnelHandler.ServeHTTP)))

	// 本地卷 WebDAV 挂载面（roadmap P1 服务端 WebDAV）：/dav/ 经 authMiddleware
	// 认证（SproxySig/APIKey），按 owner 解析租户 user 桶根 → webdav.NewHandler。
	// 任意 WebDAV 客户端（curl/文件管理器/rsync）直接读写本服务存储（owner 隔离）。
	// webdav.enabled=false（缺省）不装配（零回归）；true 时装配。
	if cfg.WebDAV.Enabled {
		log.Info("WEBDAV-REGISTER", "enabled", cfg.WebDAV.Enabled)
		srvMux.Handle("/dav/", h.authMiddleware(http.HandlerFunc(h.davService().Handler)))
	} else {
		log.Info("WEBDAV-SKIP", "enabled", cfg.WebDAV.Enabled)
	}

	// S3 兼容服务端（roadmap P2）：/s3/<key> 经 SigV4 验签（Authorization
	// AWS4-HMAC-SHA256，AK = sproxy 凭据 → ring 查 SK 验签）→ owner 卷。
	srvMux.Handle("/s3/", http.HandlerFunc(h.s3Service().Handler))

	// Web UI（v2 为唯一入口；旧页 web/static 根级页面已于 v2 切换完成后下线）。
	// 仍以 /ui/ 为挂载前缀：v2 页面用相对路径 `../shared/…`/`../sclient/…`/`../vendor/…`
	// 引用 web/static 根下的共享层与第三方库，故静态树整体挂在 /ui/ 下、由 /ui/v2/ 起服务。
	subFS, err := fs.Sub(web.StaticFS, "static")
	if err != nil {
		h.logger.Error("web static fs sub error", "error", err)
	} else {
		fileServer := http.StripPrefix("/ui/", http.FileServer(http.FS(subFS)))
		srvMux.Handle("GET /ui/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Security-Policy",
				"default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:;")
			fileServer.ServeHTTP(w, r)
		}))
		// /ui/ 精确路径（末斜杠、无子路径）301 → /ui/v2/：旧页 index.html 已删除，
		// 落在这里的请求（书签/外链/旧文档）统一导向 v2。`{$}` 只精确匹配 /ui/，
		// 不吞 /ui/v2/、/ui/shared/… 等真实静态资源（更具体模式优先于 /ui/ 子树）。
		srvMux.Handle("GET /ui/{$}", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/ui/v2/", http.StatusMovedPermanently)
		}))
	}

	// GET / -> /ui/v2/ 重定向已在上面 health 路由表内声明（`GET /{$}` 只精确匹配根路径：
	// Go 1.22+ ServeMux 中 "GET /" 是 catch-all，会把 /foobar 也 301；{$} 使未知路径 404）。
}
