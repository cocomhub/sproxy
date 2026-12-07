// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"net/http"

	"github.com/cocomhub/sproxy/pkg/server/uiprefs"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// uiPrefsRoute 把「以 uiprefs.Service 为接收者」的 handler 适配成路由表要求的
// `func(*Handlers, http.ResponseWriter, *http.Request)`（与 cacheSvcRoute 同形）。
func uiPrefsRoute(fn func(*uiprefs.Service, http.ResponseWriter, *http.Request)) func(*Handlers, http.ResponseWriter, *http.Request) {
	return func(h *Handlers, w http.ResponseWriter, r *http.Request) {
		fn(h.uiPrefs, w, r)
	}
}

// tenantResolver 返回 owner → 租户根的解析器（uiprefs 域只需要这一项能力）。
func tenantResolver(h *Handlers) func(string) *storage.Tenant {
	return func(owner string) *storage.Tenant { return h.tenantFor(owner) }
}

// DeleteDefaultSoft 报告 owner 的「默认删除」是否为软删。
func (h *Handlers) DeleteDefaultSoft(owner string) bool {
	if h == nil || h.uiPrefs == nil {
		return true // 安全默认：软删
	}
	return h.uiPrefs.DeleteDefaultSoft(owner)
}

var _ = context.Background
