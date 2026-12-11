// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_nav_focus_e2e_test.go —— 导航相关键盘契约的两条回归锁定（2026-12-11 真实浏览器实测）：
//
//  1. 窄屏分区左栏是抽屉（transform 移出屏幕）；关闭态必须 inert，否则 Tab 走进 x≈-288 的
//     不可见按钮「焦点消失」。桌面态必须可聚焦。
//  2. 键盘切路由/分区（g c / Alt+N）后，旧面板被 hidden ⇒ 焦点掉回 <body>。必须把焦点交给
//     新内容（页面标题或分区标题），否则下一次 Tab 从文档开头重来。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_NarrowRailIsInertWhenClosed(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(500, 800); err != nil {
		t.Fatalf("设置窄屏视口: %v", err)
	}
	stubV2Shell(t, page)
	if _, err := page.Goto(baseURL + "/ui/v2/#/system/volumes"); err != nil {
		t.Fatalf("打开卷分区: %v", err)
	}
	if err := waitLoc(page, "#v2-sys-nav-toggle", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("窄屏未渲染分区切换按钮: %v", err)
	}

	// ① 关闭态：左栏 inert，且离屏按钮**不可聚焦**。
	if werr := waitEval(page, `() => {
		const nav = document.getElementById('v2-sys-nav');
		if (!nav || !nav.hasAttribute('inert')) { return false; }
		const item = nav.querySelector('[data-cs]');
		item.focus();
		return document.activeElement !== item;
	}`); werr != nil {
		m, _ := page.Evaluate(`() => { const nav = document.getElementById('v2-sys-nav'); const it = nav.querySelector('[data-cs]'); it.focus(); return { inert: nav.hasAttribute('inert'), focused: document.activeElement === it, x: Math.round(it.getBoundingClientRect().x) }; }`, nil)
		t.Fatalf("窄屏关闭的左栏必须 inert（实际 %v）: %v", m, werr)
	}

	// ② 打开：解除 inert、焦点进入左栏、Tab 留在抽屉内。
	if err := page.Locator("#v2-sys-nav-toggle").Click(); err != nil {
		t.Fatalf("点分区切换: %v", err)
	}
	if werr := waitEval(page, `() => {
		const nav = document.getElementById('v2-sys-nav');
		const toggle = document.getElementById('v2-sys-nav-toggle');
		return !nav.hasAttribute('inert') && nav.contains(document.activeElement) &&
			toggle.getAttribute('aria-expanded') === 'true';
	}`); werr != nil {
		m, _ := page.Evaluate(`() => { const nav = document.getElementById('v2-sys-nav'); return { inert: nav.hasAttribute('inert'), inNav: nav.contains(document.activeElement) }; }`, nil)
		t.Fatalf("打开的左栏应可聚焦且焦点在栏内（实际 %v）: %v", m, werr)
	}
	for i := 0; i < 12; i++ {
		if err := page.Keyboard().Press("Tab"); err != nil {
			t.Fatalf("Tab: %v", err)
		}
	}
	if in, _ := page.Evaluate(`() => document.getElementById('v2-sys-nav').contains(document.activeElement)`, nil); in != true {
		t.Fatalf("抽屉打开时 Tab 必须留在栏内（焦点逃到 %v）", in)
	}

	// ③ Esc：关闭 + inert 恢复 + 焦点回到切换按钮。
	if err := page.Keyboard().Press("Escape"); err != nil {
		t.Fatalf("Esc: %v", err)
	}
	if werr := waitEval(page, `() => {
		const nav = document.getElementById('v2-sys-nav');
		const toggle = document.getElementById('v2-sys-nav-toggle');
		const item = nav.querySelector('[data-cs]');
		item.focus();
		return nav.hasAttribute('inert') && document.activeElement === toggle;
	}`); werr != nil {
		m, _ := page.Evaluate(`() => { const nav = document.getElementById('v2-sys-nav'); const it = nav.querySelector('[data-cs]'); it.focus(); return { inert: nav.hasAttribute('inert'), onToggle: document.activeElement === document.getElementById('v2-sys-nav-toggle'), focusedItem: document.activeElement === it }; }`, nil)
		t.Fatalf("Esc 后左栏应恢复 inert 且焦点回到切换按钮（实际 %v）: %v", m, werr)
	}
}

func TestV2_KeyboardRouteChangeKeepsFocus(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("打开文件页: %v", err)
	}
	if err := waitLoc(page, "#v2-search", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("搜索框未渲染: %v", err)
	}

	// 焦点放在文件页的一个控件上（切换路由后它会随面板隐藏 ⇒ 焦点本会掉到 body）。
	// 注意**不能**用搜索框：输入框会消费字符键（`g c` 应让给输入，不触发快捷键）。
	if _, err := page.Evaluate(`() => {
		const btn = [...document.querySelectorAll('#v2-main-content button')].find((b) => b.getClientRects().length);
		if (!btn) { return false; }
		btn.focus();
		return btn === document.activeElement;
	}`, nil); err != nil {
		t.Fatalf("聚焦文件页控件: %v", err)
	}
	// 键盘 `g c` 跳到控制台。
	for _, k := range []string{"g", "c"} {
		if err := page.Keyboard().Press(k); err != nil {
			t.Fatalf("按键 %s: %v", k, err)
		}
	}
	if werr := waitEval(page, `() => {
		const ae = document.activeElement;
		if (!ae || ae === document.body) { return false; }
		if (location.hash.indexOf('#/console') !== 0) { return false; }
		// 焦点必须在**可见**的新内容里：页面标题（跨域跳转）或本域分区标题。
		return ae.getClientRects().length > 0 &&
			(ae.id === 'v2-title' || !!ae.closest('[data-cspane]:not([hidden])'));
	}`); werr != nil {
		m, _ := page.Evaluate(`() => { const ae = document.activeElement; return { tag: ae.tagName, id: ae.id, txt: (ae.textContent || '').trim().slice(0, 12) }; }`, nil)
		t.Fatalf("g c 后焦点必须落在新内容上（实际 %v）: %v", m, werr)
	}

	// Alt+→ 切分区：焦点必须跟着到新分区（不能停在标题上不动）。
	if err := page.Keyboard().Press("Alt+ArrowRight"); err != nil {
		t.Fatalf("Alt+→: %v", err)
	}
	if werr := waitEval(page, `() => {
		const ae = document.activeElement;
		return !!ae && ae.getClientRects().length > 0 && !!ae.closest('[data-cspane]:not([hidden])');
	}`); werr != nil {
		m, _ := page.Evaluate(`() => { const ae = document.activeElement; return { tag: ae.tagName, id: ae.id, txt: (ae.textContent || '').trim().slice(0, 12), hash: location.hash }; }`, nil)
		t.Fatalf("Alt+→ 后焦点应进入新分区（实际 %v）: %v", m, werr)
	}
}

// stubV2Shell 为外壳相关用例打桩：卷/统计/偏好/任务/事项等接口返回空体，避免真实后端差异。
func stubV2Shell(t *testing.T, page playwright.Page) {
	t.Helper()
	body := `{"volumes":[],"files":[],"total":0,"prefs":{},"stats":{},"tasks":[],"items":[],"entries":[]}`
	for _, pat := range []string{
		"**/api/volumes", "**/api/volumes/user", "**/api/ui/prefs", "**/api/stats", "**/api/files?*",
		"**/api/cloud/tasks?*", "**/api/issues?**", "**/api/trash", "**/api/config",
	} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}
}
