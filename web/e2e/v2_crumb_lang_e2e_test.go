// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_crumb_lang_e2e_test.go —— 面包屑必须跟随语言，且显示**用户可读**分区名。
//
// 缺陷背景（2026-12-10 真实浏览器实测）：中文界面显示 `Console / shares`（英文 + 内部键名），
// 因为旧实现用 `v2i18n.text()`（zh→en 查表，不看当前语言）翻译中文常量，
// 且分区名选择器 `.rail-txt` 并不存在，回退成内部键名。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_CrumbFollowsLanguageAndUsesVisibleNames(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	for _, pat := range []string{"**/api/shares*", "**/api/issues*", "**/api/volumes*", "**/api/secrets*"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"shares":[],"items":[],"issues":[],"volumes":[],"secrets":[]}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}
	if _, err := page.Goto(baseURL + "/ui/v2/#/console/shares"); err != nil {
		t.Fatalf("打开控制台·分享链接: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-crumb", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("面包屑未出现: %v", err)
	}

	// 中文：必须是「控制台 / 分享链接」，不能出现英文或内部键名。
	assertCrumb(t, page, "控制台 / 分享链接")

	// 切到英文：同一位置必须是英文（不是内部键名 shares）。
	if _, err := page.Evaluate(`() => { window.v2i18n.setLang('en'); }`, nil); err != nil {
		t.Fatalf("切换英文: %v", err)
	}
	assertCrumb(t, page, "Console / Shared links")

	// 切回中文（确认可逆，而不是一次性渲染）。
	if _, err := page.Evaluate(`() => { window.v2i18n.setLang('zh'); }`, nil); err != nil {
		t.Fatalf("切回中文: %v", err)
	}
	assertCrumb(t, page, "控制台 / 分享链接")
}

// assertCrumb 等面包屑出现期望文案，并给出「实际值」便于定位（英文/内部键名是最常见回归）。
func assertCrumb(t *testing.T, page playwright.Page, want string) {
	t.Helper()
	waitTextVisible(t, page, "#v2-cs-crumb", want, float64(e2eWindow(0).Milliseconds()))
	if got := mustText(page, "#v2-cs-crumb"); !strings.Contains(got, want) {
		t.Fatalf("面包屑 = %q，期望包含 %q（出现英文/内部键名说明又在查表或选择器错了）", got, want)
	}
}
