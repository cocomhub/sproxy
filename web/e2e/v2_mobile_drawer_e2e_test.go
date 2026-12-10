// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_mobile_drawer_e2e_test.go —— 窄屏（≤900px）的分区抽屉契约。
//
// 缺陷背景（2026-12-10 真实浏览器实测，600px）：点「☰ 分区」后 `aria-expanded` 变成 true，
// 但左栏 `#v2-sys-nav` 仍是 `display: none` —— 窄屏用的是**抽屉**（`transform: translateX(-100%)`
// + `[data-rail-open=true]` 恢复），而旧的「窄屏隐藏侧栏」规则 `.rail { display: none }`
// 把分区左栏一并隐藏 ⇒ 移动端**无法切换控制台/系统分区**（只能靠 Alt+1..9，手机没有这些键）。
//
// 同时锁：抽屉打开时焦点进入当前分区项、遮罩可见、Esc 关闭并归还焦点、点项后自动收起。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_MobileSectionDrawerOpensTrapsAndCloses(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(600, 900); err != nil {
		t.Fatalf("设置窄屏视口: %v", err)
	}
	for _, pat := range []string{"**/api/volumes*", "**/api/secrets*", "**/api/cache/pools*"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"volumes":[],"secrets":[],"pools":[],"entries":[],"total":0}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}
	if _, err := page.Goto(baseURL + "/ui/v2/#/system"); err != nil {
		t.Fatalf("打开系统页: %v", err)
	}
	if err := waitLoc(page, "#v2-sys-nav-toggle", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("窄屏「分区」按钮未出现: %v", err)
	}

	// ① 关闭态：左栏在视口外（translateX(-100%)），不是 display:none。
	before, err := page.Evaluate(`() => {
		const nav = document.getElementById('v2-sys-nav');
		const r = nav.getBoundingClientRect();
		return { left: Math.round(r.left), width: Math.round(r.width), display: getComputedStyle(nav).display };
	}`, nil)
	if err != nil {
		t.Fatalf("读关闭态: %v", err)
	}
	b, _ := before.(map[string]interface{})
	if b["display"] == "none" {
		t.Fatalf("分区左栏被 display:none 隐藏 —— 抽屉永远打不开（旧 CSS 冲突）")
	}
	if l, _ := b["left"].(int); l >= 0 {
		t.Fatalf("关闭态左栏应在视口外（left<0），实际 left=%v", l)
	}

	// ② 打开：左栏进入视口、遮罩可见、焦点进入当前分区项、aria-expanded=true。
	if err := page.Locator("#v2-sys-nav-toggle").Click(); err != nil {
		t.Fatalf("点开分区抽屉: %v", err)
	}
	if werr := waitEval(page, `() => {
		const nav = document.getElementById('v2-sys-nav');
		const r = nav.getBoundingClientRect();
		const back = document.getElementById('v2-sys-nav-back');
		const toggle = document.getElementById('v2-sys-nav-toggle');
		return Math.round(r.left) >= 0 && r.width > 100 &&
			!!(back && !back.hidden && back.getClientRects().length > 0) &&
			toggle.getAttribute('aria-expanded') === 'true' &&
			!!(document.activeElement && document.activeElement.getAttribute('data-cs'));
	}`); werr != nil {
		t.Fatalf("抽屉未真正打开（左栏进视口 / 遮罩 / aria-expanded / 焦点）: %v", werr)
	}

	// ③ Esc 关闭并归还焦点。
	if err := page.Keyboard().Press("Escape"); err != nil {
		t.Fatalf("按 Esc: %v", err)
	}
	if werr := waitEval(page, `() => {
		const nav = document.getElementById('v2-sys-nav');
		return nav.getBoundingClientRect().left < 0 &&
			document.getElementById('v2-sys-nav-toggle').getAttribute('aria-expanded') === 'false' &&
			document.activeElement && document.activeElement.id === 'v2-sys-nav-toggle';
	}`); werr != nil {
		t.Fatalf("Esc 后应关闭抽屉并把焦点还给「分区」按钮: %v", werr)
	}

	// ④ 点分区项 ⇒ 导航到该分区并自动收起。
	if err := page.Locator("#v2-sys-nav-toggle").Click(); err != nil {
		t.Fatalf("再次点开: %v", err)
	}
	if err := waitLoc(page, `#v2-sys-nav [data-cs="cache"]`, playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("抽屉内分区项不可见: %v", err)
	}
	if err := page.Locator(`#v2-sys-nav [data-cs="cache"]`).Click(); err != nil {
		t.Fatalf("点分区项: %v", err)
	}
	if werr := waitEval(page, `() => {
		const nav = document.getElementById('v2-sys-nav');
		return location.hash === '#/system/cache' && nav.getBoundingClientRect().left < 0 &&
			document.getElementById('v2-sys-nav-toggle').getAttribute('aria-expanded') === 'false';
	}`); werr != nil {
		h, _ := page.Evaluate(`() => location.hash`, nil)
		t.Fatalf("点分区项应导航到 #/system/cache 并收起抽屉（实际 %v）: %v", h, werr)
	}
}
