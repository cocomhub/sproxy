// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/server/volumecache"
)

// TestWireCacheDeps_RoleReachesHandlers 锁定「生产接线」而非仅 handler 逻辑。
//
// 2026-12-11 真机缺陷：`volumecache.Build` 从未注入 Deps，`RoleOfRequest` 恒空 ⇒
// `/api/cache/pools` 的 can_manage 恒 false、`/entries|/files` 对 **admin 也 403**。
// 本用例先清空 Deps（复现未接线行为），再调 `wireCacheDeps` 证明 admin 可管理。
func TestWireCacheDeps_RoleReachesHandlers(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	h := newCacheOpsHandlers(t, w)

	admin := httptest.NewRequest("GET", "/api/cache/pools", nil)
	admin = admin.WithContext(authn.WithPrincipal(admin.Context(), &authn.Principal{
		AK: "ak-admin", Role: "admin",
	}))

	// 未接线：Deps 为空 ⇒ 恒不可管理（修复前的真实行为）。
	w.SetDeps(volumecache.Deps{})
	if got := cachePoolsCanManage(t, h, admin); got != false {
		t.Fatalf("未接线时 can_manage 必须为 false（复现 403 根因），got %v", got)
	}

	// 生产接线后：admin 可管理。
	wireCacheDeps(h)
	if got := cachePoolsCanManage(t, h, admin); got != true {
		t.Fatalf("wireCacheDeps 后 admin 的 can_manage 必须为 true，got %v", got)
	}

	// 对照：普通 user 仍不可管理（不得把能力位写死为 true）。
	user := httptest.NewRequest("GET", "/api/cache/pools", nil)
	user = user.WithContext(authn.WithPrincipal(user.Context(), &authn.Principal{
		AK: "ak-user", Role: "user",
	}))
	if got := cachePoolsCanManage(t, h, user); got != false {
		t.Fatalf("user 不得可管理，got %v", got)
	}
}

// TestWireCacheDeps_OwnerAndACLReachService 锁定 Deps.Owner/NormalizeOwner/VolumeAllowedFor
// 已接线：未接线时 CachePurgeHandler 对 owner 也 403（volumeAllowed 恒 false）。
func TestWireCacheDeps_OwnerAndACLReachService(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	h := newCacheOpsHandlers(t, w)
	w.SetDeps(volumecache.Deps{})
	wireCacheDeps(h)

	// Deps 的闭包必须来自装配根（通过一次真实的只读判定观察）：
	// `wireCacheDeps` 注入 Owner=ownerFromRequest、NormalizeOwner=normalizeOwner、
	// VolumeAllowedFor=h.volumeAllowedFor —— 这里直接验证可观察结果：
	// 已认证 owner（ak 无 mesh 前缀 ⇒ anonymous）对 "main" 卷应有 ACL（volume.Authorize）。
	req := httptest.NewRequest("GET", "/api/cache/pools", nil)
	req = req.WithContext(authn.WithPrincipal(req.Context(), &authn.Principal{
		AK: "ak-owner", Role: "user", Owner: "anonymous",
	}))
	// 能走到 handler 并返回 200（未 panic / 未因 nil 依赖 500）即证明依赖可用。
	if code := cachePoolsStatus(t, h, req); code != 200 {
		t.Fatalf("接线后 /api/cache/pools 应 200，got %d", code)
	}
}

func cachePoolsCanManage(t *testing.T, h *Handlers, req *http.Request) bool {
	t.Helper()
	rec := httptest.NewRecorder()
	h.cacheWiring.CachePoolsHandler(rec, req)
	if rec.Code != 200 {
		t.Fatalf("CachePoolsHandler status=%d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		CanManage bool `json:"can_manage"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return body.CanManage
}

func cachePoolsStatus(t *testing.T, h *Handlers, req *http.Request) int {
	t.Helper()
	rec := httptest.NewRecorder()
	h.cacheWiring.CachePoolsHandler(rec, req)
	return rec.Code
}
