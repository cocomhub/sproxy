// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_settings_unsaved_e2e_test.go —— 设置面板：改了「跳过二次确认」没保存就关闭，必须提示（不能静默丢）。
//
// 缺陷背景（2026-12-07，人工使用体验）：该复选框此前**没标脏**，
// ① 迟到的 GET /api/ui/prefs 回填会把用户刚勾的选项改回去；② 关闭面板时修改静默丢失。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_SettingsWarnsOnUnsavedPrefs(t *testing.T) {
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	prefs := `{"prefs":{"delete":{"default_mode":"soft","skip_confirm":false}}}`
	if err := page.Route("**/api/ui/prefs", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(prefs),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route prefs: %v", err)
	}
	for _, pat := range []string{"**/api/auth/**", "**/api/volumes", "**/api/volumes/user", "**/api/stats", "**/api/version"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"volumes":[],"stats":{}}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := page.Locator("#v2-settings-open").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("打开设置: %v", err)
	}
	if err := waitLoc(page, "#v2-set-skip-confirm", playwright.WaitForSelectorStateVisible, 6000); err != nil {
		t.Fatalf("设置面板未打开: %v", err)
	}
	// 勾上「跳过二次确认」（制造未保存修改）。
	if err := page.Locator("#v2-set-skip-confirm").Check(playwright.LocatorCheckOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("勾选: %v", err)
	}
	// Esc 关闭 ⇒ 必须先弹确认。
	if err := page.Keyboard().Press("Escape"); err != nil {
		t.Fatalf("Esc: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("有未保存设置时关闭应先确认: %v", err)
	}
	// 取消 ⇒ 面板仍在、勾选保留。
	if err := page.Locator("#v2-confirm [data-act=cancel]").Click(
		playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("取消: %v", err)
	}
	if err := waitLoc(page, "#v2-settings", playwright.WaitForSelectorStateVisible, 3000); err != nil {
		t.Fatalf("取消后面板应仍打开: %v", err)
	}
	if checked, _ := page.Locator("#v2-set-skip-confirm").IsChecked(); !checked {
		t.Fatalf("取消后勾选应保留")
	}
}
