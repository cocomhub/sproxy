// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// cache_ops_line_e2e_test.go —— 池卡片下方「性能观测」行的行为锁定。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

const opsLinePoolsBody = `{"pools":[{"name":"ui-pool","used":1024,"capacity":536870912,
 "entries":3,"awaiting_upload":0,"hits":5,"misses":1,"ui_owned":true,
 "storages":[{"index":0,"root":"/tmp/c","used":1024,"max_bytes":536870912,
   "available":1,"available_known":true,"unavailable":false}],
 "ops":{"flushes":12,"access_flushes":34,"flush_nanos_max":4100200,
   "snapshot_calls":5,"snapshot_nanos_max":1800300,
   "evict_rounds":3,"evict_entries":17,"evict_nanos_max":2044000,
   "verify_rounds":2,"verify_nanos_max":900000}}]}`

// TestCachePoolsAdmin_ShowsOpsLine 锁定 `ops` 分区在池卡片上可见（此前该字段**无人消费**）。
func TestCachePoolsAdmin_ShowsOpsLine(t *testing.T) {
	// sproxy:serial: Playwright 浏览器 fixture 共享页面/路由拦截状态，串行更稳。
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.Route("**/api/cache/pools", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(opsLinePoolsBody),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route: %v", err)
	}
	cacheE2EOpenConsoleSection(t, page, baseURL, "cache")
	if err := waitLoc(page, "#v2-cp-body tr", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("等待池表: %v", err)
	}
	txt, err := page.Locator("#v2-cp-body tr").First().TextContent()
	if err != nil {
		t.Fatalf("读取池行: %v", err)
	}
	for _, want := range []string{"落盘", "淘汰", "核对", "4.1ms", "900µs"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("性能观测行缺少 %q：%s", want, txt)
		}
	}
}
