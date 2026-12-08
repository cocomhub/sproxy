// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"net/http"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/server/eventbus"
)

// eventsRoute 把「以 eventbus.Service 为接收者」的 handler 适配成路由表要求的
// `func(*Handlers, http.ResponseWriter, *http.Request)`（与 cacheSvcRoute 同形）。
func eventsRoute(fn func(*eventbus.Service, http.ResponseWriter, *http.Request)) func(*Handlers, http.ResponseWriter, *http.Request) {
	return func(h *Handlers, w http.ResponseWriter, r *http.Request) {
		fn(h.events, w, r)
	}
}

// eventBus 返回事件总线单例（装配层调用点保持不变）。
func (h *Handlers) eventBus() *eventbus.EventBus {
	if h == nil || h.events == nil {
		return nil
	}
	return h.events.Bus()
}

// OnFileEvent 实现 files.EventListener（装配层：领域事件 → 事件总线）。
func (r filesRuntime) OnFileEvent(action, owner, rel string, size int64) {
	if bus := r.h.eventBus(); bus != nil {
		bus.OnFileEvent(action, owner, rel, size)
	}
}

var _ files.EventListener = filesRuntime{}
