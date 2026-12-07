// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/cocomhub/sproxy/pkg/server/secretsview"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// secretsViewRoute 把「以 secretsview.Service 为接收者」的 handler 适配成路由表要求的
// `func(*Handlers, http.ResponseWriter, *http.Request)`（与 cacheSvcRoute 同形）。
func secretsViewRoute(fn func(*secretsview.Service, http.ResponseWriter, *http.Request)) func(*Handlers, http.ResponseWriter, *http.Request) {
	return func(h *Handlers, w http.ResponseWriter, r *http.Request) {
		fn(h.secretsView, w, r)
	}
}

// ReadOwnerDefaultSecret 转发到 secretsview（装配层导出包装，供 cmd/sproxy 使用）。
func ReadOwnerDefaultSecret(ctx context.Context, set *registry.Set, owner, name string, logger *slog.Logger) ([]byte, error) {
	return secretsview.ReadOwnerDefaultSecret(ctx, set, owner, name, logger)
}
