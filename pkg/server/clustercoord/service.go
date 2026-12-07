// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package clustercoord

import (
	"log/slog"
	"net/http"
	"sync/atomic"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/pkg/server/config"
)

// Service 是集群协调面的装配态（节点注册表 + 配置 + 日志）。
//
// 为什么用字段而非 Deps 闭包：本域只有 3 项装配态，且都在装配期一次写入、
// 之后只读（注册表在 StateStore 就绪后注入，配置指针随热重载更新）⇒ 闭包无收益；
// 字段让包内测试可零值构造 `&Service{}` 再逐项赋值（无需夹具样板）。
type Service struct {
	nodeRegistry *NodeRegistry
	cfgPtr       *atomic.Pointer[config.Config]
	logger       *slog.Logger
}

// SetNodeRegistry 注入集群节点注册表（nil = 单节点零回归）。
func (s *Service) SetNodeRegistry(r *NodeRegistry) {
	if s == nil {
		return
	}
	s.nodeRegistry = r
}

// SetConfig 注入配置指针（随热重载更新；nil = 未装配）。
func (s *Service) SetConfig(p *atomic.Pointer[config.Config]) {
	if s == nil {
		return
	}
	s.cfgPtr = p
}

// SetLogger 注入日志器（nil ⇒ 不记录）。
func (s *Service) SetLogger(l *slog.Logger) {
	if s == nil {
		return
	}
	s.logger = l
}

// sendError 写出错误 JSON（与装配层 writeAIError 同协议：httpjson.SendError）。
func sendError(w http.ResponseWriter, code int, msg string) {
	httpjson.SendError(w, code, msg)
}
