// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_drawer_route_away_e2e_test.go —— 离开文件视图必须关闭详情抽屉。
// 2026-12-13 实测：切到回收站后抽屉仍开着（遮罩盖新页面），焦点被放到它的关闭按钮。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_DrawerClosesWhenLeavingFiles(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	files := `{"files":[{"name":"a.txt","size":12,"checksum":"0000000000000000000000000000000000000000000000000000000000000000","mod_time":1766000000000000000,"is_dir":false}],"total":1,"has_more":false}`
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(files),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	// 详情读取（meta/version/share）不需要真实数据：返回空对象即可（抽屉要能打开）。
	for _, pat := range []string{"**/api/files/meta?*", "**/api/versions?*", "**/api/share?*", "**/api/files/stat?*"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("打开文件页: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name=\"a.txt\"] [data-action=\"detail\"]", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("行内详情按钮未渲染: %v", err)
	}
	if err := page.Locator("#v2-file-body tr[data-name=\"a.txt\"] [data-action=\"detail\"]").Click(); err != nil {
		t.Fatalf("打开详情: %v", err)
	}
	if err := waitEval(page, `() => document.getElementById('v2-drawer').getAttribute('aria-hidden') === 'false'`); err != nil {
		t.Fatalf("抽屉应打开: %v", err)
	}
	// 切到回收站（显式导航）⇒ 抽屉必须关闭 + 遮罩隐藏 + 焦点不留在抽屉内
	if _, err := page.Evaluate(`() => { location.hash = '#/trash'; return true; }`, nil); err != nil {
		t.Fatalf("切换路由: %v", err)
	}
	if err := waitEval(page, `() => {
		const d = document.getElementById('v2-drawer');
		const back = document.getElementById('v2-dr-backdrop');
		const inDrawer = !!(document.activeElement && d.contains(document.activeElement));
		return d.getAttribute('aria-hidden') === 'true' && d.hasAttribute('inert') &&
			!!back && back.hidden === true && !inDrawer;
	}`); err != nil {
		v, _ := page.Evaluate(`() => ({ a: document.getElementById('v2-drawer').getAttribute('aria-hidden'), inert: document.getElementById('v2-drawer').hasAttribute('inert'), focusInDrawer: document.getElementById('v2-drawer').contains(document.activeElement) })`, nil)
		t.Fatalf("离开文件视图后抽屉应关闭且焦点不留在里面（实际 %v）: %v", v, err)
	}
}
