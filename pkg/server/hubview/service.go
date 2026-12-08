// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package hubview 承载 hub 的**查询/管理视图面**（节点列表 / 统计 / 服务发现 /
// 联邦节点表 / 移除节点）。
//
// 设计要点（用户 2026-12-05）：**不同领域各自一个 Service**，领域数据领域自持；
// 依赖经 `Deps` 以**函数类型**注入 ⇒ 装配顺序不受限（DHT / 联邦客户端可能在
// `RegisterRoutes` 之后才注入，闭包惰性取值即可，不需要 Set* 转发方法）。
//
// **不是数据集**：`/api/hub/signal/*`、`/api/relay/*` 等中继与信令端点持有连接/泵，
// 仍在装配层（它们是数据面，不是只读视图）。
package hubview

import (
	"log/slog"
	"net/http"

	"github.com/cocomhub/sproxy/internal/slogutil"
	"github.com/cocomhub/sproxy/pkg/tunnel/hub"
)

// errMsgHubNotEnabled 是 hub 未装配时的统一文案（与装配层 errors.go 同值；
// 本包不得 import pkg/server ⇒ 自带一份）。
const errMsgHubNotEnabled = "hub 未启用"

// errMsgJSONEncode 是响应编码失败的统一文案（与装配层 errors.go 同值；日志用）。
const errMsgJSONEncode = "JSON encode error"

// Deps 是 hub 视图面所需的全部外部能力。
type Deps struct {
	// RouteTable 返回 hub 路由表（nil = hub 未启用 ⇒ 端点 404）。
	RouteTable func() *hub.MeshRouteTable
	// DHT 返回 Kademlia DHT（nil = 不启用 DHT 候选）。
	DHT func() hub.DHT
	// FedClient 返回联邦客户端（nil = 未配置联邦）。
	FedClient func() *hub.FederationClient
	// Mesh 从请求派生 mesh 名（装配层注入 meshFromRequest；nil ⇒ 返回空串 = 默认 mesh）。
	Mesh func(*http.Request) string
	// Logger 是业务日志器（nil → slog.Default）。
	Logger *slog.Logger
}

// Service 是 hub 视图面处理器集合。
type Service struct{ d Deps }

// New 构造 hub 视图服务。
func New(d Deps) *Service { return &Service{d: d} }

// routeTable / dht / fedClient 是 **nil 安全访问器**：`Deps` 里是函数类型，
// 未注入时字段本身为 nil，直接调用会 panic（搬迁时实测）。所有调用点必须走这里。
func (s *Service) routeTable() *hub.MeshRouteTable {
	if s.d.RouteTable == nil {
		return nil
	}
	return s.d.RouteTable()
}

func (s *Service) dht() hub.DHT {
	if s.d.DHT == nil {
		return nil
	}
	return s.d.DHT()
}

func (s *Service) fedClient() *hub.FederationClient {
	if s.d.FedClient == nil {
		return nil
	}
	return s.d.FedClient()
}

// mesh 是 nil 安全的 mesh 派生（未注入 Mesh ⇒ 空串 = 默认 mesh）。
func (s *Service) mesh(r *http.Request) string {
	if s.d.Mesh == nil {
		return ""
	}
	return s.d.Mesh(r)
}

// logger 是 nil 安全的日志器（未注入 ⇒ slog.Default）。
func (s *Service) logger() *slog.Logger {
	return slogutil.Default(s.d.Logger)
}
