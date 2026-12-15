// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"net/http"

	"github.com/cocomhub/sproxy/pkg/server/uservolume"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/server/volumesettings"
	"github.com/cocomhub/sproxy/pkg/state"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// AttachVolumeSettingsStores 把「卷设置持久化后端」注入到支持它的卷后端
// （设计 §5.3：外部卷后端的 Create/Update/DeleteVolumeSettings 要求先注入 store，
// 否则返回 ErrSettingsStoreUnavailable）。启动时跑一次；集群后端晚到卷同样适用。
func AttachVolumeSettingsStores(h *Handlers) {
	if h == nil || h.volSet == nil {
		return
	}
	if h.stateStore == nil {
		// 默认单机部署（state_store.type 缺省/local 且非集群）不会装配 StateStore，但
		// LocalStateStore 本就实现了 Get/Put/CAS ⇒ 用**轻量本地实例**兜底，让「卷设置
		// 持久化」在默认部署下也成立。**不调 SetStateStore**：那会把分享/索引也切到
		// StateStore 后端（更大的行为变更，不属于本功能）。
		h.volumeSettingsLocalStore = state.NewLocalStateStore(h.volumeSettingsStateDir(), nil)
		// 兜底实例就绪后立刻接线，后面循环里的 ensureStoreInjected 才能用它。
		h.wireVolumeSettings()
	}
	for _, v := range h.volSet.All() {
		be := h.volSet.ExternalFor(v.Owner, v.Name)
		if be == nil {
			continue
		}
		h.volumeSettings.EnsureStoreInjectedFor(v.Owner, v.Name, be)
	}
	// 缓存开关（装配层分区）同样需要持久化后端：此刻 StateStore/本地兜底已就绪，
	// 绑定后立即把持久化的运行期开关应用到已装配的缓存装饰器（启动收敛）。
	if h.cacheWiring != nil {
		h.cacheWiring.BindSettingsStore(registry.NewStateSettingsStore(h.settingsStateStore()))
	}
	// 判据 30：localStore 是值注入 ⇒ 兜底实例建好后必须重接线。
	h.wireVolumeSettings()
}

// volumeSettingsStateDir 返回卷设置本地兜底存储目录（`<存储根>/state/volume-settings`）。
// 与 StateStore 的 `<存储根>/state` 同根不同子目录：即便将来启用 StateStore 也不会互相干扰。
func (h *Handlers) volumeSettingsStateDir() string { return h.volumeSettings.StateDir() }

// ensureSettingsStoreInjected 见 volumesettings.Service.ensureStoreInjected（薄转发）。
func (h *Handlers) ensureSettingsStoreInjected(name string, be registry.ExternalBackend) {
	h.volumeSettings.EnsureStoreInjected(name, be)
}

// settingsStateStore 见 volumesettings.Service.stateStoreFn（薄转发）。
func (h *Handlers) settingsStateStore() state.StateStore { return h.volumeSettings.StateStoreFn() }

// volumeSetFn 供 volumesettings.Service 取卷集。
func (h *Handlers) volumeSetFn() *registry.Set { return h.volSet }

// wireVolumeSettings 把卷设置面的窄能力注入 volumesettings.Service。
func (h *Handlers) wireVolumeSettings() {
	if h == nil || h.volumeSettings == nil {
		return
	}
	h.volumeSettings.SetDeps(h.volumeSetFn, func() *uservolume.Store { return h.userVolumes }, func() *Config {
		if h.cfgPtr == nil {
			return nil
		}
		return h.cfgPtr.Load()
	},
		func() state.StateStore { return h.stateStore }, h.volumeSettingsLocalStore, h.cacheWiring,
		func(v volume.Volume, owner string) (int64, bool, string) {
			return h.volumeStatusMeta(v, owner)
		},
		h.logger,
		func(ctx context.Context, evt volumesettings.Record) {
			h.RecordAudit(ctx, AuditEvent{
				Action: evt.Action, Volume: evt.Volume, ObjectType: evt.ObjectType,
				Object: evt.Object, Result: evt.Result, Detail: evt.Detail,
			})
		})
}

// volumesettingsRoute 把「以 volumesettings.Service 为接收者」的 handler 适配成路由表形态。
func volumesettingsRoute(fn func(*volumesettings.Service, http.ResponseWriter, *http.Request)) func(*Handlers, http.ResponseWriter, *http.Request) {
	return func(h *Handlers, w http.ResponseWriter, r *http.Request) {
		fn(h.volumeSettings, w, r)
	}
}

// roleOfRequest 返回请求者角色（admin / user / ""）。共享给多处 ACL 判定。
func roleOfRequest(r *http.Request) string {
	if p := authn.PrincipalFrom(r.Context()); p != nil {
		return p.Role
	}
	return ""
}
