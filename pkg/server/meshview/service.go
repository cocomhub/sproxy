// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package meshapi 承载 mesh 视图的**只读 HTTP 面**（`/api/mesh/status`、`/api/mesh/acl`）。
//
// 下放依据（装配根瘦身 P2 收尾）：这两个端点只读配置与运行态快照，不持有任何写状态
// ⇒ 是装配根里「零风险可搬」的一类。搬迁后装配根只保留 `SetMeshRuntimeInfo` 的接线。
//
// 依赖经 `Deps` 以**函数类型**注入（照 pkg/server/verify 模板）：本包不持有 `*Handlers`，
// 也不 import `pkg/server`（R6）。
package meshview

import (
	"net/http"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/router"
)

// Deps 是 mesh 视图所需的全部外部能力（nil 安全由各调用点自行兜底）。
type Deps struct {
	// Cfg 返回当前配置快照（nil = 未就绪，端点返回空视图）。
	Cfg func() *config.Config
	// RuntimeInfo 返回运行态快照（nil = 未装配，仅有配置态）。
	RuntimeInfo func() MeshRuntimeInfo
	// Owner 从请求派生 owner（装配层注入 ownerFromRequest）。
	Owner func(*http.Request) string
	// NormalizeOwner 归一化 owner（装配层注入 normalizeOwner）。
	NormalizeOwner func(string) string
}

// Service 是 mesh 视图的处理器集合。
type Service struct {
	d Deps
}

// New 构造 mesh 视图服务。
func New(d Deps) *Service { return &Service{d: d} }

// Routes 声明本包拥有的 URL 子路径（相对前缀；鉴权分类由装配层决定）。
func (s *Service) Routes() []router.Route[http.HandlerFunc] {
	return []router.Route[http.HandlerFunc]{
		{Method: "GET", Path: "/status", Server: router.ClassAuth, Local: router.ClassTunnel, H: s.StatusHandler}, // Mutating=false（只读视图）
		{Method: "GET", Path: "/acl", Server: router.ClassAuth, Local: router.ClassTunnel, H: s.ACLHandler},       // Mutating=false（只读视图）
	}
}

// RoutePrefix 是本包路由组前缀（R38 依赖该常量的字面量）。
const RoutePrefix = "/api/mesh"

// cfg / owner / normalizeOwner 是 **nil 安全访问器**（Deps 字段为函数类型，
// 未注入时字段本身为 nil，直接调用会 panic —— 搬迁时实测）。
func (s *Service) cfg() *config.Config {
	if s == nil || s.d.Cfg == nil {
		return nil
	}
	return s.d.Cfg()
}

func (s *Service) owner(r *http.Request) string {
	if s == nil || s.d.Owner == nil {
		return ""
	}
	return s.d.Owner(r)
}

func (s *Service) normalizeOwner(v string) string {
	if s == nil || s.d.NormalizeOwner == nil {
		return v
	}
	return s.d.NormalizeOwner(v)
}
