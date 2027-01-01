// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumecache

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/accesskey"
)

// TestCachePagination_RejectsInvalidExplicitParams 锁定缓存分页参数显式校验：
// 非整数/负数/0 limit 不得静默回落默认（否则运维把拼错参数误当空/首屏结果）。
func TestCachePagination_RejectsInvalidExplicitParams(t *testing.T) {
	t.Parallel()
	bad := []struct{ name, query string }{
		{"limit_abc", "limit=abc"},
		{"limit_zero", "limit=0"},
		{"limit_negative", "limit=-1"},
		{"limit_overflow", "limit=999999999999999999999"},
		{"offset_abc", "offset=abc"},
		{"offset_negative", "offset=-1"},
	}
	t.Run("files", func(t *testing.T) {
		w, _ := newCacheFilesFixture(t)
		h := newCacheFilesHandlers(t, w, false)
		for _, tc := range bad {
			rr := doCacheFiles(t, h, string(accesskey.RoleAdmin), "/api/cache/pools/"+cacheWiringTestPool+"/files?"+tc.query)
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("files %s: status=%d want 400 body=%s", tc.name, rr.Code, rr.Body.String())
			}
		}
	})
	t.Run("entries", func(t *testing.T) {
		w, _ := newCacheOpsFixture(t, nil)
		h := newCacheOpsHandlers(t, w)
		routes := cacheAdminRoutes(h)
		for _, tc := range bad {
			target := "/api/cache/pools/" + cacheWiringTestPool + "/entries?" + tc.query
			rr := httptest.NewRecorder()
			routes.ServeHTTP(rr, cacheAdminReq(t, string(accesskey.RoleAdmin), http.MethodGet, target, ""))
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("entries %s: status=%d want 400 body=%s", tc.name, rr.Code, rr.Body.String())
			}
			if !strings.Contains(rr.Body.String(), "limit") && !strings.Contains(rr.Body.String(), "offset") {
				t.Fatalf("entries %s: 错误应指明非法参数: %s", tc.name, rr.Body.String())
			}
		}
	})
}
