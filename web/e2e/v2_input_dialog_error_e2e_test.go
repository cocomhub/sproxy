// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_input_dialog_error_e2e_test.go —— 新建目录对话框的校验错误显示在框内并关联输入框。
//
// 缺陷背景（2026-12-05）：`submitDialog()` 校验失败只弹全局 toast（不关联字段、框已关无法就地改正），
// 与 `v2confirm` 的字段错误契约（#1802）不一致 —— 同类的两个输入对话框两套行为。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

// TestV2_MkdirDialogShowsInlineError 锁「非法名称 ⇒ 框内 alert + aria-invalid + describedby + 框不关」。
func TestV2_MkdirDialogShowsInlineError(t *testing.T) {
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"files":[],"total":0}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	if err := page.Route("**/api/volumes", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusOK),
			Body:    playwright.String(`{"volumes":[{"name":"demo","type":"local","state":"healthy"}]}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route volumes: %v", err)
	}
	if err := page.Route("**/api/volumes/user", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"volumes":[]}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route user volumes: %v", err)
	}

	if _, err := page.Goto(baseURL+"/ui/v2/", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := page.Locator(".nav[data-route=files]").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("进入文件页: %v", err)
	}
	mkdir := page.Locator("#v2-mkdir")
	if err := waitLoc(page, "#v2-mkdir", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("新建目录按钮未出现: %v", err)
	}
	if err := mkdir.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点新建目录: %v", err)
	}
	if err := waitLoc(page, "#v2-dlg-input", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("输入对话框未出现: %v", err)
	}
	// 非法名称（含 "/" 会被单段名校验拒绝）。
	if err := page.Locator("#v2-dlg-input").Fill("bad/name"); err != nil {
		t.Fatalf("填入非法名: %v", err)
	}
	if err := page.Locator("[data-dlg=ok]").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点确定: %v", err)
	}
	if err := waitLoc(page, "#v2-dlg-err", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("框内错误未显示: %v", err)
	}
	raw, err := page.Evaluate(`() => {
		const err = document.querySelector('#v2-dlg-err');
		const input = document.querySelector('#v2-dlg-input');
		const modal = err ? err.closest('.modal-backdrop') : null;
		return {
			role: err ? err.getAttribute('role') : '',
			live: err ? err.getAttribute('aria-live') : '',
			invalid: input ? input.getAttribute('aria-invalid') : '',
			describedby: input ? input.getAttribute('aria-describedby') : '',
			dialogOpen: modal ? !modal.hidden : false,
			focused: document.activeElement === input
		};
	}`, nil)
	if err != nil {
		t.Fatalf("读取状态: %v", err)
	}
	m, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("状态 = %v", raw)
	}
	if s, _ := m["role"].(string); s != "alert" {
		t.Fatalf("错误块 role = %q，应为 alert", s)
	}
	if s, _ := m["live"].(string); s != "assertive" {
		t.Fatalf("错误块 aria-live = %q，应为 assertive", s)
	}
	if s, _ := m["invalid"].(string); s != "true" {
		t.Fatalf("输入框 aria-invalid = %q，应为 true", s)
	}
	if s, _ := m["describedby"].(string); s != "v2-dlg-err" {
		t.Fatalf("输入框 aria-describedby = %q，应指向错误块", s)
	}
	if open, _ := m["dialogOpen"].(bool); !open {
		t.Fatal("校验失败时对话框不应关闭（否则用户无法就地改正）")
	}
	if focused, _ := m["focused"].(bool); !focused {
		t.Fatal("校验失败后焦点应回到输入框")
	}
	if err := page.Locator("[data-dlg=cancel]").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("取消: %v", err)
	}
}
