// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"net/http"

	"github.com/cocomhub/sproxy/pkg/server/volumecache"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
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
