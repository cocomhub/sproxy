// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_search_escape_e2e_test.go —— 搜索框里按 Esc 必须清空查询（有内容时）。
//
// 缺陷背景（2026-12-07，人工使用体验 / 键盘）：此前 Esc 在搜索框里**什么也不做**
// （全局处理器把 input 当 typing 让出），用户只能手动全选删除；而「Esc 清空搜索」是通用期待。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_SearchEscapeClearsQuery(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	body := `{"files":[{"name":"alpha.txt","size":1,"is_dir":false,"mod_time":1700000000000000000,"checksum":"c1"}],"total":1}`
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user", "**/api/ui/prefs"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"volumes":[],"prefs":{}}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/#/files", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-search", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("搜索框未渲染: %v", err)
	}
	// 输入查询并回车（进入搜索态）。
	if err := page.Locator("#v2-search").Fill("alpha"); err != nil {
		t.Fatalf("填查询: %v", err)
	}
	if err := page.Keyboard().Press("Enter"); err != nil {
		t.Fatalf("回车: %v", err)
	}
	if err := waitLoc(page, "#v2-search-clear:not([hidden])", playwright.WaitForSelectorStateVisible, 6000); err != nil {
		t.Fatalf("搜索后应显示「清除」按钮: %v", err)
	}
	// ① 在搜索框里按 Esc ⇒ 查询被清空，且焦点仍在搜索框。
	if err := page.Locator("#v2-search").Focus(); err != nil {
		t.Fatalf("聚焦搜索框: %v", err)
	}
	if err := page.Keyboard().Press("Escape"); err != nil {
		t.Fatalf("按 Esc: %v", err)
	}
	val, err := page.Locator("#v2-search").InputValue()
	if err != nil {
		t.Fatalf("读搜索框: %v", err)
	}
	if val != "" {
		t.Fatalf("Esc 后搜索框应清空，实际 %q", val)
	}
	focused, err := page.Evaluate(`(function(){return document.activeElement && document.activeElement.id;})()`)
	if err != nil {
		t.Fatalf("读焦点: %v", err)
	}
	if got, _ := focused.(string); got != "v2-search" {
		t.Fatalf("有内容时 Esc 应只清空、保持焦点在搜索框，实际焦点 %q", got)
	}
	// ② 已空时再按 Esc ⇒ 退出输入框（焦点离开搜索框）。
	if err := page.Keyboard().Press("Escape"); err != nil {
		t.Fatalf("再按 Esc: %v", err)
	}
	focused2, _ := page.Evaluate(`(function(){return document.activeElement && document.activeElement.id;})()`)
	if got, _ := focused2.(string); got == "v2-search" {
		t.Fatalf("已空时 Esc 应让输入框失焦")
	}
}
