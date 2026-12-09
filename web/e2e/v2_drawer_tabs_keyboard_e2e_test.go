// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_drawer_tabs_keyboard_e2e_test.go —— 文件详情抽屉的页签契约（ARIA tabs + 键盘）。
//
// 缺陷背景（2026-12-10 真实浏览器实测）：`role="tablist"` 里只有 `aria-selected` 的裸 button，
// 没有 `role="tab"`/`aria-controls`，面板也不是 `tabpanel`，方向键完全无效 ——
// 读屏用户听不到「选项卡」，键盘用户只能靠 Tab 逐个过且不知道当前页签控制哪个面板。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_DrawerTabsAreAriaTabsAndKeyboardReachable(t *testing.T) {
	t.Parallel()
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
	for _, pat := range []string{"**/api/files/meta*", "**/api/versions*", "**/api/shares*", "**/api/volumes*", "**/api/ui/prefs"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"meta":{},"versions":[],"shares":[],"volumes":[],"extra":{},"prefs":{}}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("打开文件页: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("文件行未渲染: %v", err)
	}
	if err := page.Locator("#v2-file-body tr").First().Locator("button").First().Click(); err != nil {
		t.Fatalf("打开详情抽屉: %v", err)
	}
	if err := waitLoc(page, "#v2-drawer .dr-tabs", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("页签未出现: %v", err)
	}

	// ① 语义：每个页签是 role=tab + aria-controls，且只有一个 tabindex=0（roving）。
	got, err := page.Evaluate(`() => {
		const tabs = [...document.querySelectorAll('[data-drtab]')];
		return tabs.map((b) => ({
			role: b.getAttribute('role'),
			controls: b.getAttribute('aria-controls'),
			tabindex: b.getAttribute('tabindex'),
			selected: b.getAttribute('aria-selected'),
		}));
	}`, nil)
	if err != nil {
		t.Fatalf("读取页签语义: %v", err)
	}
	list, _ := got.([]interface{})
	if len(list) != 4 {
		t.Fatalf("页签数量 = %d，期望 4", len(list))
	}
	zero := 0
	for _, raw := range list {
		m, _ := raw.(map[string]interface{})
		if m["role"] != "tab" {
			t.Fatalf("页签缺少 role=tab：%v", m)
		}
		controls, _ := m["controls"].(string)
		if controls == "" {
			t.Fatalf("页签缺少 aria-controls：%v", m)
		}
		if m["tabindex"] == "0" {
			zero++
		}
	}
	if zero != 1 {
		t.Fatalf("roving tabindex 应只有 1 个 0，实际 %d 个", zero)
	}
	// 面板语义：role=tabpanel + aria-labelledby 指回页签。
	panes, err := page.Evaluate(`() => [...document.querySelectorAll('[data-drpane]')].map((p) => ({
		role: p.getAttribute('role'), label: p.getAttribute('aria-labelledby'),
	}))`, nil)
	if err != nil {
		t.Fatalf("读取面板语义: %v", err)
	}
	pl, _ := panes.([]interface{})
	if len(pl) != 4 {
		t.Fatalf("面板数量 = %d，期望 4", len(pl))
	}
	for _, raw := range pl {
		m, _ := raw.(map[string]interface{})
		if m["role"] != "tabpanel" || m["label"] == "" {
			t.Fatalf("面板缺少 tabpanel 语义：%v", m)
		}
	}

	// ② 键盘：焦点在第一个页签上，→ 移到第二个并切换面板，← 回到第一个。
	if err := page.Locator("#v2-drtab-info").Focus(); err != nil {
		t.Fatalf("聚焦首个页签: %v", err)
	}
	if err := page.Keyboard().Press("ArrowRight"); err != nil {
		t.Fatalf("按 →: %v", err)
	}
	if err := waitEval(page, `() => document.activeElement && document.activeElement.id === 'v2-drtab-meta'`); err != nil {
		t.Fatalf("→ 后焦点应在 Meta 页签: %v", err)
	}
	if err := waitEval(page, `() => {
		const b = document.getElementById('v2-drtab-meta');
		const p = document.getElementById('v2-drpane-meta');
		return b.getAttribute('aria-selected') === 'true' && p && !p.hidden;
	}`); err != nil {
		t.Fatalf("→ 后应选中 Meta 并显示对应面板: %v", err)
	}
	if err := page.Keyboard().Press("ArrowLeft"); err != nil {
		t.Fatalf("按 ←: %v", err)
	}
	if err := waitEval(page, `() => document.activeElement && document.activeElement.id === 'v2-drtab-info'`); err != nil {
		t.Fatalf("← 后焦点应回到概览页签: %v", err)
	}
	// Home/End 到首/末。
	if err := page.Keyboard().Press("End"); err != nil {
		t.Fatalf("按 End: %v", err)
	}
	if err := waitEval(page, `() => document.activeElement && document.activeElement.id === 'v2-drtab-share'`); err != nil {
		t.Fatalf("End 应跳到最后一个页签: %v", err)
	}
	if err := page.Keyboard().Press("Home"); err != nil {
		t.Fatalf("按 Home: %v", err)
	}
	if err := waitEval(page, `() => document.activeElement && document.activeElement.id === 'v2-drtab-info'`); err != nil {
		t.Fatalf("Home 应跳回第一个页签: %v", err)
	}
}

// waitEval 轮询页面表达式直到为真（超时即失败）。用 WaitForFunction 而不是固定 sleep。
func waitEval(page playwright.Page, expr string) error {
	_, err := page.WaitForFunction(expr, nil, playwright.PageWaitForFunctionOptions{Timeout: e2eTimeout()})
	return err
}
