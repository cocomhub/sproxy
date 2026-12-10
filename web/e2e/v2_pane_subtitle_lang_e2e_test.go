// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_pane_subtitle_lang_e2e_test.go —— 页副标题必须「域 / 分区」且跟随语言。
//
// 缺陷背景（2026-12-10 真实浏览器实测）：控制台/系统副标题恒为「/ 概览」「/ 基础设施」，
// 同时另有一条面包屑显示「控制台 / 分享链接」——同一处两个说法且副标题是错的。
// 修法：删掉重复面包屑，副标题从**已渲染 DOM**（导航标签 span / 左栏 .rail-txt）取名。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_PaneSubtitleFollowsPaneAndLanguage(t *testing.T) {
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
	if err := waitLoc(page, "#v2-subtitle", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("副标题未出现: %v", err)
	}

	// 中文：必须是「控制台 / 分享链接」，不能是「/ 概览」（与当前分区矛盾），也不能是英文/内部键名。
	assertPaneSubtitle(t, page, "控制台 / 分享链接")

	// 切英文：同一位置必须是英文（不是内部键名 shares）。
	if _, err := page.Evaluate(`() => { window.v2i18n.setLang('en'); }`, nil); err != nil {
		t.Fatalf("切换英文: %v", err)
	}
	assertPaneSubtitle(t, page, "Console / Shared links")

	// 切回中文（可逆，不是一次性渲染）。
	if _, err := page.Evaluate(`() => { window.v2i18n.setLang('zh'); }`, nil); err != nil {
		t.Fatalf("切回中文: %v", err)
	}
	assertPaneSubtitle(t, page, "控制台 / 分享链接")

	// 系统域的分区同样要显示（此前恒为「/ 基础设施」）。
	if _, err := page.Goto(baseURL + "/ui/v2/#/system/cache"); err != nil {
		t.Fatalf("打开系统·缓存池: %v", err)
	}
	assertPaneSubtitle(t, page, "系统 / 缓存池")
}

// assertPaneSubtitle 等副标题出现期望文案，并给出实际值便于定位。
func assertPaneSubtitle(t *testing.T, page playwright.Page, want string) {
	t.Helper()
	waitTextVisible(t, page, "#v2-subtitle", want, float64(e2eWindow(0).Milliseconds()))
	if got := mustText(page, "#v2-subtitle"); !strings.Contains(got, want) {
		t.Fatalf("页副标题 = %q，期望包含 %q", got, want)
	}
}
