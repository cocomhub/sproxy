// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_more_menu_keyboard_e2e_test.go —— 窄屏「更多」菜单必须支持方向键（role=menu 的基本期待）。
//
// 缺陷背景（2026-12-07，人工使用体验 / 键盘）：此前只有「点开 + Tab」；未勾选文件时三个项都禁用，
// 键盘用户展开菜单后**一个可聚焦项都没有**（焦点仍在 toggle 上），也不知道菜单已经打开。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_MoreMenuKeyboardNavigation(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	body := `{"files":[{"name":"a.txt","size":1,"is_dir":false,"mod_time":1700000000000000000,"checksum":"c1"}],"total":1}`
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

	// 窄屏（≤760px）才折叠成菜单。
	if err := page.SetViewportSize(600, 900); err != nil {
		t.Fatalf("设窄屏: %v", err)
	}
	if _, err := page.Goto(baseURL+"/ui/v2/#/files", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("文件行未渲染: %v", err)
	}
	// 勾选一个文件（让菜单项可用）。
	if err := page.Locator("#v2-file-body tr input.cb").First().Check(
		playwright.LocatorCheckOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("勾选文件: %v", err)
	}
	toggle := page.Locator("#v2-more-toggle")
	if err := toggle.Focus(); err != nil {
		t.Fatalf("聚焦更多按钮: %v", err)
	}
	// ① 在 toggle 上按 ↓ ⇒ 展开且焦点进入第一个菜单项。
	if err := page.Keyboard().Press("ArrowDown"); err != nil {
		t.Fatalf("按 ↓: %v", err)
	}
	expanded, err := toggle.GetAttribute("aria-expanded")
	if err != nil || expanded != "true" {
		t.Fatalf("按 ↓ 后菜单应展开（aria-expanded=%q, err=%v）", expanded, err)
	}
	active, err := page.Evaluate(`(function(){var a=document.activeElement; return a ? (a.id || a.tagName) : 'none';})()`)
	if err != nil {
		t.Fatalf("读焦点: %v", err)
	}
	if got, _ := active.(string); got != "v2-batch-delete" {
		t.Fatalf("按 ↓ 后焦点应在第一个菜单项 v2-batch-delete，实际 %q", got)
	}
	// ② 再按 ↓ ⇒ 到第二项。
	if err := page.Keyboard().Press("ArrowDown"); err != nil {
		t.Fatalf("再按 ↓: %v", err)
	}
	active2, _ := page.Evaluate(`(function(){var a=document.activeElement; return a ? (a.id || a.tagName) : 'none';})()`)
	if got, _ := active2.(string); got != "v2-batch-rename" {
		t.Fatalf("再按 ↓ 后焦点应在 v2-batch-rename，实际 %q", got)
	}
	// ③ Esc ⇒ 收起并把焦点还给 toggle。
	if err := page.Keyboard().Press("Escape"); err != nil {
		t.Fatalf("按 Esc: %v", err)
	}
	expanded2, _ := toggle.GetAttribute("aria-expanded")
	if expanded2 != "false" {
		t.Fatalf("Esc 后菜单应收起（aria-expanded=%q）", expanded2)
	}
	active3, _ := page.Evaluate(`(function(){var a=document.activeElement; return a ? (a.id || a.tagName) : 'none';})()`)
	if got, _ := active3.(string); got != "v2-more-toggle" {
		t.Fatalf("Esc 后焦点应回到 v2-more-toggle，实际 %q", got)
	}
}
