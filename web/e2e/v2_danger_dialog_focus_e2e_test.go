// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_danger_dialog_focus_e2e_test.go —— 破坏性确认默认聚焦「取消」，回车不会误删。
//
// 缺陷背景（2026-12-07，人工使用体验 / 防误删）：此前所有确认都聚焦「确定」——
// 破坏性动作（删除/清空/强制丢弃）里，用户一次回车就直接执行了。

import (
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_DangerConfirmFocusesCancelAndEnterDoesNotDelete(t *testing.T) {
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
	var deletes int32
	if err := page.Route("**/delete?*", func(route playwright.Route) {
		atomic.AddInt32(&deletes, 1)
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"success":true}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route delete: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user", "**/api/ui/prefs"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"volumes":[{"name":"demo","type":"local","state":"healthy"}],"prefs":{}}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := page.Locator(".nav[data-route=files]").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("进入文件页: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("文件行未渲染: %v", err)
	}
	if err := page.Locator("#v2-file-body tr").First().Locator("button[data-action=delete]").Click(
		playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点删除: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("确认框未出现: %v", err)
	}
	// 焦点必须在「取消」上（不是「删除」）。
	raw, _ := page.Evaluate(`() => {
		const a = document.activeElement;
		return { act: a ? a.getAttribute('data-act') : '', tag: a ? a.tagName : '' };
	}`, nil)
	m, _ := raw.(map[string]any)
	if act, _ := m["act"].(string); act != "cancel" {
		t.Fatalf("破坏性确认的初始焦点应在「取消」，实际 data-act=%q", act)
	}
	// 直接回车：不得触发删除（焦点在取消上 ⇒ 回车 = 取消）。
	if err := page.Keyboard().Press("Enter"); err != nil {
		t.Fatalf("回车: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm", playwright.WaitForSelectorStateHidden, 5000); err != nil {
		t.Fatalf("回车应关闭对话框: %v", err)
	}
	if n := atomic.LoadInt32(&deletes); n != 0 {
		t.Fatalf("回车不得触发删除请求（实际 %d 次）", n)
	}
}
