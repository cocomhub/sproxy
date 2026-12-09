// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_g_shortcuts_e2e_test.go —— `g` 序列必须覆盖**全部顶层路由**，且播报用可见名字。
//
// 缺陷背景（2026-12-10）：
//   ① 新增顶层路由「系统」后，`g` 序列仍只有 f/t/r/c —— 键盘用户到不了系统页，帮助里也没写；
//   ② 播报读的是内部标识符（「已切换到 system」「控制台分区：shares」），读屏用户听不懂；
//   ③ 英文模式下播报把导航计数徽标念进去（「Switched to Files6」）。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_GNavigatesToSystemAndAnnouncesVisibleName(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	for _, pat := range []string{"**/api/volumes*", "**/api/secrets*", "**/api/files?*"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"files":[],"volumes":[],"secrets":[],"total":0}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}
	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("打开文件页: %v", err)
	}
	if err := waitLoc(page, "[data-panel=files]", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("文件页未就绪: %v", err)
	}

	// ① g s ⇒ 进「系统」页（两次按键必须在 900ms 内，Go 侧同一 goroutine 连续 Press 足够快）。
	if err := page.Keyboard().Press("g"); err != nil {
		t.Fatalf("按 g: %v", err)
	}
	if err := page.Keyboard().Press("s"); err != nil {
		t.Fatalf("按 s: %v", err)
	}
	if _, err := page.WaitForFunction(`() => location.hash.indexOf('#/system') === 0`, nil,
		playwright.PageWaitForFunctionOptions{Timeout: e2eTimeout()}); err != nil {
		h, _ := page.Evaluate(`() => location.hash`, nil)
		t.Fatalf("g s 未进入系统页（hash=%v）: %v", h, err)
	}

	// ② 播报是**可见名字**（中文界面读「系统」，不读 `system`）。
	if _, err := page.WaitForFunction(`() => {
		const l = document.getElementById('v2-live');
		return !!(l && l.textContent && l.textContent.indexOf('系统') >= 0 && l.textContent.indexOf('system') < 0);
	}`, nil, playwright.PageWaitForFunctionOptions{Timeout: e2eTimeout()}); err != nil {
		got, _ := page.Evaluate(`() => (document.getElementById('v2-live') || {}).textContent`, nil)
		t.Fatalf("播报应为可见名字（含「系统」且不含内部键名 system），实际 %v: %v", got, err)
	}

	// ③ 英文模式：播报是英文且**不带计数徽标**（旧实现读成「Switched to Files6」）。
	if _, err := page.Evaluate(`() => { window.v2i18n.setLang('en'); }`, nil); err != nil {
		t.Fatalf("切换英文: %v", err)
	}
	if err := page.Keyboard().Press("g"); err != nil {
		t.Fatalf("按 g: %v", err)
	}
	if err := page.Keyboard().Press("f"); err != nil {
		t.Fatalf("按 f: %v", err)
	}
	if _, err := page.WaitForFunction(`() => {
		const l = document.getElementById('v2-live');
		const t = l ? (l.textContent || '') : '';
		return t.indexOf('Switched to') === 0 && !/[0-9]/.test(t);
	}`, nil, playwright.PageWaitForFunctionOptions{Timeout: e2eTimeout()}); err != nil {
		got, _ := page.Evaluate(`() => (document.getElementById('v2-live') || {}).textContent`, nil)
		t.Fatalf("英文播报应无数字（计数徽标被读进去了），实际 %q: %v", got, err)
	}
}
