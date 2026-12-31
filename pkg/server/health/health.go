// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package health 承载服务端**公开探针与基础端点**（`/livez`、`/readyz`、`/healthz`、
// `/version`、`/` 重定向）。
//
// 为什么独立成包（Phase 6 判据 52）：这些端点此前是装配根 `handlers_endpoints.go` 里的
// 5 个 `(*Handlers)` 方法 + 在 `routes_public.go` 逐条手写注册。它们只依赖两个窄能力
// （就绪检查 + 版本号），与业务域无关，却是每个部署都会打到的公开面 —— 归位后
// 装配层只剩一次 `router.Register`。
//
// 语义（迁移逐字保留，判据 32）：
//   - `/livez` 是**纯进程存活探针**（不访问任何外部依赖，进程活着即 200）；
//   - `/readyz` 与 `/healthz` 走**同一个**就绪检查（任一已创建的 UploadStore 停止 ⇒ 503 + 原因）；
//   - `/version` 输出 `Version: x\nBuildAt: y\n`（text/plain）；
//   - `/` 精确路径 301 → `/ui/v2/`（`GET /{$}` 不吞未知路径）。
package health

import (
	"fmt"
	"net/http"

	"github.com/cocomhub/sproxy/internal/httpx"
	"github.com/cocomhub/sproxy/pkg/server/router"
)

// Deps 是基础端点的窄能力。
type Deps struct {
	// Ready 执行就绪检查：返回 (healthy, detail)。nil = 恒就绪（旧装配/测试）。
	Ready func() (bool, string)
	// Version / BuildAt 是构建元数据（`/version` 输出）。
	Version string
	BuildAt string
}

// Service 是公开探针与基础端点的载体。
type Service struct{ d Deps }

// New 构造基础端点载体。
func New(d Deps) *Service { return &Service{d: d} }

// ready 执行就绪检查（nil 安全：未注入 ⇒ 恒就绪）。
func (s *Service) ready() (bool, string) {
	if s == nil || s.d.Ready == nil {
		return true, "OK"
	}
	return s.d.Ready()
}

// HandleLivez 是纯进程存活探针：不访问任何外部依赖，进程活着即 200 OK。
func (s *Service) HandleLivez(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set(httpx.HeaderContentType, httpx.ContentTypeTextPlain)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("OK"))
}

// HandleReadyz 是就绪探针：依赖未就绪（任一 store 停止）返回 503。
func (s *Service) HandleReadyz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set(httpx.HeaderContentType, httpx.ContentTypeTextPlain)
	healthy, detail := s.ready()
	if !healthy {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(detail))
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("OK"))
}

// HandleHealthz 保持原语义（兼容现有监控），实现复用 readyz 的就绪检查。
func (s *Service) HandleHealthz(w http.ResponseWriter, r *http.Request) {
	s.HandleReadyz(w, r)
}

// HandleVersion 输出构建元数据（`Version: x\nBuildAt: y\n`）。
func (s *Service) HandleVersion(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set(httpx.HeaderContentType, httpx.ContentTypeTextPlain)
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprintf(w, "Version: %s\nBuildAt: %s\n", s.d.Version, s.d.BuildAt)
}

// HandleRoot 把根路径 301 重定向到 Web UI v2（`GET /{$}` 精确匹配，未知路径仍 404）。
func (s *Service) HandleRoot(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/ui/v2/", http.StatusMovedPermanently)
}

// RoutePrefix 是本组路由的空前缀（路径本身是绝对路径）。
const RoutePrefix = ""

// Routes 返回公开探针与基础端点（仅 srvMux：Local 为 ClassNone）。
func (s *Service) Routes() []router.Route[http.HandlerFunc] {
	return []router.Route[http.HandlerFunc]{
		{Method: "GET", Path: "/livez", Server: router.ClassPublic, Local: router.ClassNone, H: s.HandleLivez},
		{Method: "GET", Path: "/readyz", Server: router.ClassPublic, Local: router.ClassNone, H: s.HandleReadyz},
		{Method: "GET", Path: "/healthz", Server: router.ClassPublic, Local: router.ClassNone, H: s.HandleHealthz},
		{Method: "GET", Path: "/version", Server: router.ClassPublic, Local: router.ClassNone, H: s.HandleVersion},
		{Method: "GET", Path: "/{$}", Server: router.ClassPublic, Local: router.ClassNone, H: s.HandleRoot},
	}
}
