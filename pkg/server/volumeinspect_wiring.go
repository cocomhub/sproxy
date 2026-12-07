// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"net/http"

	"github.com/cocomhub/sproxy/pkg/server/volumeinspect"
)

// volumeInspectRoute 把「以 volumeinspect.Service 为接收者」的 handler 适配成路由表
// 要求的 `func(*Handlers, http.ResponseWriter, *http.Request)`（与 cacheSvcRoute 同形）。
func volumeInspectRoute(fn func(*volumeinspect.Service, http.ResponseWriter, *http.Request)) func(*Handlers, http.ResponseWriter, *http.Request) {
	return func(h *Handlers, w http.ResponseWriter, r *http.Request) {
		fn(h.volumeInspect, w, r)
	}
}
