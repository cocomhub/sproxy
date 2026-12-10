// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"net/http"

	"github.com/cocomhub/sproxy/pkg/server/volumecache"
	"github.com/cocomhub/sproxy/pkg/server/volumesettings"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// cacheSvcRoute 把「以 Service 为接收者」的 handler 适配成路由表要求的
// `func(*Handlers, http.ResponseWriter, *http.Request)`。
//
// 为什么需要适配器：缓存域的 HTTP 面已整体下放到 `pkg/server/volumecache`
// （Service 化），而路由表 `router.Route[func(*Handlers, ...)]` 的 H 字段绑定
// 装配根接收者。这里用**一个**适配器覆盖全部缓存路由，而不是在 Handlers 上
// 逐个加薄包装方法（那会形成 11 个「只做转发」的重复方法）。
func cacheSvcRoute(fn func(*volumecache.Service, http.ResponseWriter, *http.Request)) func(*Handlers, http.ResponseWriter, *http.Request) {
	return func(h *Handlers, w http.ResponseWriter, r *http.Request) {
		fn(h.cacheWiring, w, r)
	}
}

// wireCacheDeps 把缓存域需要的跨域能力注入 `volumecache.Service`。
//
// **为什么必须有这个函数**（2026-12-11 实测缺陷）：`volumecache.Build` 只构造池，
// 从未注入 Deps；`deps.go` 里所有访问器都 nil 安全 ⇒ 生产路径上
// `RoleOfRequest` 恒为 ""、`VolumeAllowedFor` 恒 false、`EmitEvent` 恒丢弃：
//   - `GET /api/cache/pools/{name}/entries|files|fs-stat` 对**所有人** 403
//     （包括 credentials.json 里 role=admin 的 AK）；
//   - `GET /api/cache/pools` 的 `can_manage` 恒 false、盘根恒脱敏；
//   - `POST /api/cache/purge`（owner 或 admin）恒 403；
//   - 缓存池创建/删除/条目删除的 denied/success 审计全部丢失。
//
// 测试 fixture 早已用 `SetDeps` 手工注入（cache_test_fixtures_test.go），生产却漏了
// ——这正是「单测全绿、真机全 403」的典型接线缺陷。
func wireCacheDeps(h *Handlers) {
	if h == nil || h.cacheWiring == nil {
		return
	}
	h.cacheWiring.SetDeps(volumecache.Deps{
		VolSet:           func() *registry.Set { return h.volSet },
		VolumeAllowedFor: h.volumeAllowedFor,
		Owner:            ownerFromRequest,
		NormalizeOwner:   normalizeOwner,
		RoleOfRequest:    roleOfRequest,
		EmitEvent: func(ctx context.Context, evt volumecache.Event) {
			h.RecordAudit(ctx, AuditEvent{
				Action: evt.Action, Volume: evt.Volume, ObjectType: evt.ObjectType,
				Object: evt.Object, Result: evt.Result, Detail: evt.Detail,
			})
		},
		SettingsStateStore: h.settingsStateStore,
		SettingsStateDir:   h.volumeSettingsStateDir,
		CollectVolumeSettings: func(ctx context.Context, be registry.ExternalBackend) ([]registry.VolumeSettings, bool, error) {
			if h.volumeSettings == nil {
				return nil, false, nil
			}
			return h.volumeSettings.CollectBackendSections(ctx, be)
		},
		AuditSettings: func(ctx context.Context, name, section, result, detail string) {
			h.RecordAudit(ctx, AuditEvent{
				Action: volumesettings.ActionVolumeSettingsUpdate, Volume: name,
				ObjectType: "volume", Object: name + "/" + section, Result: result, Detail: detail,
			})
		},
	})
}

// SecretdataCipherTarget 转发到缓存域的密文目标解析（装配层导出包装，供 cmd/sproxy 使用）。
func SecretdataCipherTarget(v volume.Volume) (base, prefix string, whole, ok bool) {
	return volumecache.SecretdataCipherTarget(v)
}

// CachePool 按名取已装配的缓存池（nil 安全；未装配 ⇒ nil）。
//
// 供 cmd/sproxy 在卷补装期取池（缓存域已下放到 pkg/server/volumecache）。
func (h *Handlers) CachePool(name string) *cache.Pool {
	if h == nil || h.cacheWiring == nil {
		return nil
	}
	return h.cacheWiring.CachePool(name)
}
