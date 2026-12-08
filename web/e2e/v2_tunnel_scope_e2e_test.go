// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_tunnel_scope_e2e_test.go —— 「加密隧道」开关必须写明作用域（只影响旧版页面）。
//
// 缺陷背景（2026-12-07，人工使用体验）：`web_tunnel` 只被**旧版页面**（`web/static/app.js`）读取以决定
// 数据面默认是否走隧道；v2 页面始终直连 + SproxySig 签名。而 v2 的「连接设置」与「配置」两处都摆着这个
// 复选框、保存后还会提示「隧道开关已保存」—— 用户以为 v2 会因此改走隧道，实际没有任何变化。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_TunnelToggleStatesItsScope(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	if err := page.Route("**/api/config", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusOK),
			Body:    playwright.String(`{"web_tunnel":true,"max_storage_bytes":0,"rate_limit_requests":0,"log_level":"info"}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route config: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user", "**/api/ui/prefs", "**/api/stats", "**/api/auth/**"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"volumes":[],"prefs":{},"stats":{}}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	// ① 连接设置面板：开关旁边必须说明「只影响旧版页面」。
	if err := page.Locator("#v2-settings-open").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("打开设置: %v", err)
	}
	if err := waitLoc(page, "#v2-set-tunnel", playwright.WaitForSelectorStateVisible, 6000); err != nil {
		t.Fatalf("设置面板未打开: %v", err)
	}
	panelText, err := page.Locator("#v2-settings").TextContent()
	if err != nil {
		t.Fatalf("读设置面板: %v", err)
	}
	if !strings.Contains(panelText, "只影响旧版页面") {
		t.Fatalf("设置面板的隧道开关必须说明只影响旧版页面: %q", panelText)
	}

	// ② 配置分区同样要有说明。
	if cerr := page.Locator("#v2-settings-close").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); cerr != nil {
		t.Fatalf("关闭设置: %v", cerr)
	}
	if _, gerr := page.Goto(baseURL+"/ui/v2/#/console/config", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); gerr != nil {
		t.Fatalf("导航(配置): %v", gerr)
	}
	if werr := waitLoc(page, "#v2-cfg-web-tunnel", playwright.WaitForSelectorStateVisible, 8000); werr != nil {
		t.Fatalf("配置分区未显示: %v", werr)
	}
	cfgText, terr := page.Locator("[data-cspane=config]").TextContent()
	if terr != nil {
		t.Fatalf("读配置分区: %v", terr)
	}
	if !strings.Contains(cfgText, "只影响旧版页面") {
		t.Fatalf("配置分区的隧道开关必须说明只影响旧版页面: %q", cfgText)
	}
}
