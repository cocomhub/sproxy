// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_drawer_focus_trap_e2e_test.go —— 抽屉的焦点契约（WCAG 2.4.3）：
//   ① 打开后焦点**进入**抽屉；
//   ② Tab 在抽屉内循环，不会跑到遮罩背后的页面；
//   ③ 关闭后焦点**还给触发者**（不是落到 body）。
//
// 缺陷背景（2026-12-07，人工使用体验）：两个抽屉都是 `role="dialog"` + 遮罩，视觉上模态，
// 但没有焦点陷阱也没有焦点归还 —— 键盘用户 Tab 会走到背后的行按钮，关闭后失去位置。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_DrawerTrapsAndRestoresFocus(t *testing.T) {
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	body := `{"files":[{"name":"a.mp4","size":1,"is_dir":false,"mod_time":1700000000,"checksum":"c1"}],"total":1}`
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	for _, pat := range []string{"**/api/files/meta*", "**/api/versions*", "**/api/shares*", "**/api/volumes", "**/api/volumes/user", "**/api/ui/prefs"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"meta":{},"versions":[],"shares":[],"volumes":[],"extra":{},"stored":{},"prefs":{}}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := page.Locator(".nav[data-route=files]").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("进入文件页: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("文件行未渲染: %v", err)
	}
	trigger := page.Locator("#v2-file-body tr").First().Locator("button[data-action=detail]")
	if err := trigger.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("打开详情: %v", err)
	}
	if err := waitLoc(page, "#v2-drawer", playwright.WaitForSelectorStateVisible, 6000); err != nil {
		t.Fatalf("检查器未打开: %v", err)
	}

	// ① 焦点进入抽屉。
	inDrawer := func() bool {
		v, err := page.Evaluate(`(function(){var d=document.getElementById('v2-drawer');
			return !!(d && d.contains(document.activeElement));})()`)
		if err != nil {
			t.Fatalf("Evaluate: %v", err)
		}
		b, _ := v.(bool)
		return b
	}
	if !inDrawer() {
		t.Fatalf("打开抽屉后焦点应在抽屉内")
	}

	// ② 连按 Tab 后焦点仍在抽屉内（不逃到背景）。
	for i := 0; i < 12; i++ {
		if err := page.Keyboard().Press("Tab"); err != nil {
			t.Fatalf("Tab: %v", err)
		}
	}
	if !inDrawer() {
		t.Fatalf("Tab 循环 12 次后焦点逃出了抽屉")
	}

	// ③ 关闭后焦点还给触发者。
	if err := page.Keyboard().Press("Escape"); err != nil {
		t.Fatalf("Esc: %v", err)
	}
	// 抽屉是**滑出式**（transform 移出视口）——Playwright 的 "hidden" 判据对它不成立
	// （元素仍有非空布局盒），所以用 aria-hidden 这个真实语义判据。
	if _, err := page.WaitForFunction(`(function(){var d=document.getElementById('v2-drawer');
		return !!(d && d.getAttribute('aria-hidden') === 'true' && d.className.indexOf('show') < 0);})()`,
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("抽屉未关闭（aria-hidden 仍为 false）: %v", err)
	}
	focused := func() string {
		v, err := page.Evaluate(`(function(){var a=document.activeElement;
			if(!a) return 'none';
			return (a.getAttribute && a.getAttribute('data-action')) || a.tagName;})()`)
		if err != nil {
			t.Fatalf("Evaluate: %v", err)
		}
		s, _ := v.(string)
		return s
	}
	if got := focused(); got != "detail" {
		t.Fatalf("关闭后焦点应还给触发按钮（data-action=detail），实际 %q", got)
	}
}
