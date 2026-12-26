// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"net/http"

	"github.com/cocomhub/sproxy/pkg/server/uservolume"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// uservolumeRoute 把「以 uservolume.Service 为接收者」的 handler 适配成路由表形态。
func uservolumeRoute(fn func(*uservolume.Service, http.ResponseWriter, *http.Request)) func(*Handlers, http.ResponseWriter, *http.Request) {
	return func(h *Handlers, w http.ResponseWriter, r *http.Request) {
		fn(h.userVolumeSvc, w, r)
	}
}

// wireUserVolumeSvc 把用户卷 HTTP 面的窄能力注入 uservolume.Service。
func (h *Handlers) wireUserVolumeSvc() {
	if h == nil {
		return
	}
	// 惰性创建（判据 30 补充：手工构造 `&Handlers{}` 的夹具不必加字面量字段）。
	if h.userVolumeSvc == nil {
		h.userVolumeSvc = &uservolume.Service{}
	}
	var caches uservolume.CacheService
	if h.cacheWiring != nil {
		caches = h.cacheWiring
	}
	h.userVolumeSvc.SetDeps(h.userVolumes, caches,
		func() *registry.Set { return h.volSet },
		h.syncMgr,
		func(v volume.Volume, owner string) (int64, bool) { return h.volumeUsage(v) },
		func(owner, name string) (string, bool) { return h.UserVolumeDisabledReason(owner, name) },
		func(ctx context.Context, owner, name string) { h.volumeSettings.ForgetFor(ctx, owner, name) },
		h.logger,
		func(ctx context.Context, evt uservolume.Record) {
			h.RecordAudit(ctx, AuditEvent{
				Action: evt.Action, Volume: evt.Volume, ObjectType: evt.ObjectType,
				Object: evt.Object, Result: evt.Result, Detail: evt.Detail,
			})
		})
	h.userVolumeSvc.SetVolumeStateProvider(h.UserVolumeRuntime.State)
	h.userVolumeSvc.SetVolumeStateClearer(h.UserVolumeRuntime.Clear)
	h.userVolumeSvc.SetAuditService(h.AuditService)
}

// SetUserVolumeStore 注入用户卷 store（装配层 new 后调用；nil 清除，路由返回 400）。
func (h *Handlers) SetUserVolumeStore(s *uservolume.Store) {
	h.userVolumes = s
	if h.cacheWiring != nil {
		h.cacheWiring.BindUserVolumeStore(s)
	}
	h.wireUserVolumeSvc()
}

// --- 缓存失效薄转发（既有调用点零改动；实现唯一在 uservolume.Service）---

func (h *Handlers) cacheInvalidateObject(name, fsPath string) {
	h.userVolumeSvc.InvalidateObject(name, fsPath)
}

func (h *Handlers) cacheInvalidatePath(name, fsPath string) {
	h.userVolumeSvc.InvalidatePath(name, fsPath)
}

func (h *Handlers) cacheInvalidatePresignTarget(name, owner, path string) {
	h.userVolumeSvc.InvalidatePresignTarget(name, owner, path)
}

// presignInvalidateTarget 是纯函数（目标卷名归一化）的装配层薄转发。
func presignInvalidateTarget(owner, path string) (string, error) {
	return uservolume.PresignInvalidateTarget(owner, path)
}
