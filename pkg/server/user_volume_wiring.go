// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"net/http"

	"github.com/cocomhub/sproxy/pkg/server/uservolume"
	"github.com/cocomhub/sproxy/pkg/server/uservolumeview"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// uservolumeviewRoute 把「以 uservolumeview.Service 为接收者」的 handler 适配成路由表形态。
func uservolumeviewRoute(fn func(*uservolumeview.Service, http.ResponseWriter, *http.Request)) func(*Handlers, http.ResponseWriter, *http.Request) {
	return func(h *Handlers, w http.ResponseWriter, r *http.Request) {
		fn(h.userVolumeView, w, r)
	}
}

// wireUserVolumeView 把用户卷 HTTP 面的窄能力注入 uservolumeview.Service。
func (h *Handlers) wireUserVolumeView() {
	if h == nil {
		return
	}
	// 惰性创建（判据 30 补充）。
	if h.userVolumeView == nil {
		h.userVolumeView = &uservolumeview.Service{}
	}
	h.userVolumeView.SetDeps(h.userVolumes, h.cacheWiring,
		func() *registry.Set { return h.volSet },
		h.syncMgr,
		func(v volume.Volume, owner string) (int64, bool) { return h.volumeUsage(v) },
		func(name string) (string, bool) { return h.UserVolumeDisabledReason(name) },
		func(ctx context.Context, name string) { h.volumeSettings.Forget(ctx, name) },
		h.logger,
		func(ctx context.Context, evt uservolumeview.Record) {
			h.RecordAudit(ctx, AuditEvent{
				Action: evt.Action, Volume: evt.Volume, ObjectType: evt.ObjectType,
				Object: evt.Object, Result: evt.Result, Detail: evt.Detail,
			})
		})
}

// SetUserVolumeStore 注入用户卷 store（装配层 new 后调用；nil 清除，路由返回 400）。
// 保留在装配根：它同时要把 store 绑定给缓存装配（BindUserVolumeStore）。
func (h *Handlers) SetUserVolumeStore(s *uservolume.Store) {
	h.userVolumes = s
	if h.cacheWiring != nil {
		h.cacheWiring.BindUserVolumeStore(s)
	}
	h.wireUserVolumeView()
}

// --- 缓存失效薄转发（既有调用点零改动；实现唯一在 uservolumeview）---

func (h *Handlers) cacheInvalidateObject(name, fsPath string) {
	h.userVolumeView.InvalidateObject(name, fsPath)
}

func (h *Handlers) cacheInvalidatePath(name, fsPath string) {
	h.userVolumeView.InvalidatePath(name, fsPath)
}

func (h *Handlers) cacheInvalidatePresignTarget(name, owner, path string) {
	h.userVolumeView.InvalidatePresignTarget(name, owner, path)
}

// presignInvalidateTarget 是纯函数（目标卷名归一化）的装配层薄转发。
func presignInvalidateTarget(owner, path string) (string, error) {
	return uservolumeview.PresignInvalidateTarget(owner, path)
}
