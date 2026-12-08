// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_route_announce_e2e_test.go —— 切换分区必须通过 aria-live 播报新分区名。
//
// 缺陷背景（2026-12-07，人工使用体验 / 无障碍）：v2 是单页应用，切换分区只切面板，焦点与文档都不变
// ⇒ 读屏用户按导航后**没有任何反馈**（不知道页面已经换了）。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_RouteChangeAnnouncesSection(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	for _, pat := range []string{"**/api/files?*", "**/api/trash*", "**/api/volumes", "**/api/volumes/user", "**/api/ui/prefs"} {
		body := `{"files":[],"total":0,"entries":[],"volumes":[],"prefs":{}}`
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/#/files", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, ".nav[data-route=trash]", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("导航栏未渲染: %v", err)
	}
	// 首屏不播报（加载即读标题），切换后才播报。
	if err := page.Locator(".nav[data-route=trash]").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("切换分区: %v", err)
	}
	if err := waitLoc(page, "[data-panel=trash]", playwright.WaitForSelectorStateVisible, 6000); err != nil {
		t.Fatalf("回收站面板未显示: %v", err)
	}
	live, err := page.Locator("#v2-live").TextContent()
	if err != nil {
		t.Fatalf("读播报区: %v", err)
	}
	if !strings.Contains(live, "回收站") {
		t.Fatalf("切换分区后 aria-live 应播报分区名（回收站），实际 %q", live)
	}
}
