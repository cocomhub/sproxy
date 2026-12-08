// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_volume_capacity_unlimited_e2e_test.go —— 不限容量的卷必须显示「不限」，不能显示「0 B」。
//
// 缺陷背景（2026-12-07，人工使用体验）：控制台卷表直接 `formatSize(capacity)` ⇒ capacity=0（服务端语义=
// 不限）被渲染成「0 B」，读起来像容量已满/零容量；而卷面板同一数据写的是「不限」—— 两页两种呈现。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_ConsoleVolumeCapacityUnlimited(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	vols := `{"volumes":[{"name":"nolimit","type":"local","mode":"rw","capacity":0,"usage":1024,` +
		`"usage_known":true,"state":"healthy"}]}`
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user"} {
		body := vols
		if pat == "**/api/volumes/user" {
			body = `{"volumes":[]}`
		}
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}
	for _, pat := range []string{"**/api/ui/prefs", "**/api/stats", "**/api/secrets*"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"prefs":{},"stats":{},"secrets":[]}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	// 控制台概览（`data-cspane=overview`）里就有卷表；`#/console/volumes` 是**另一张**卷表（卷面板）。
	if _, err := page.Goto(baseURL+"/ui/v2/#/console", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("导航(控制台): %v", err)
	}
	if err := waitLoc(page, "#v2-cs-volumes tr", playwright.WaitForSelectorStateVisible, 10000); err != nil {
		t.Fatalf("控制台卷表未渲染: %v", err)
	}
	rowText, err := page.Locator("#v2-cs-volumes tr").First().TextContent()
	if err != nil {
		t.Fatalf("读控制台卷行: %v", err)
	}
	if strings.Contains(rowText, "0 B") {
		t.Fatalf("不限容量被显示成「0 B」（应显示「不限」）: %q", rowText)
	}
	if !strings.Contains(rowText, "不限") {
		t.Fatalf("不限容量的卷应显示「不限」: %q", rowText)
	}
}
