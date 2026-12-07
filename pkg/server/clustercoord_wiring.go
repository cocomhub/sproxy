// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"net/http"

	"github.com/cocomhub/sproxy/pkg/server/clustercoord"
)

// clusterRoute 把「以 clustercoord.Service 为接收者」的 handler 适配成路由表要求的
// `func(*Handlers, http.ResponseWriter, *http.Request)`（与 cacheSvcRoute 同形）。
func clusterRoute(fn func(*clustercoord.Service, http.ResponseWriter, *http.Request)) func(*Handlers, http.ResponseWriter, *http.Request) {
	return func(h *Handlers, w http.ResponseWriter, r *http.Request) {
		fn(h.clusterCoord, w, r)
	}
}

// MarkNodeDraining 把本节点标记为 draining（优雅下线第一步）。
func (h *Handlers) MarkNodeDraining(ctx context.Context) {
	if h != nil && h.clusterCoord != nil {
		h.clusterCoord.MarkNodeDraining(ctx)
	}
}

// MarkNodeLeaving 把本节点标记为 leaving（进程即将退出）。
func (h *Handlers) MarkNodeLeaving(ctx context.Context) {
	if h != nil && h.clusterCoord != nil {
		h.clusterCoord.MarkNodeLeaving(ctx)
	}
}
