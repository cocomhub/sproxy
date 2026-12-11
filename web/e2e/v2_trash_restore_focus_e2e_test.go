// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_trash_restore_focus_e2e_test.go —— 回收站「恢复」后焦点回到列表（不落回 body）。
//
// 缺陷背景（2026-12-07）：行内动作（恢复/彻底删除/清空）会让列表整体重渲染，原按钮被销毁
// ⇒ 焦点落回 body，键盘用户每次操作都要从头 Tab。

import (
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_TrashRestoreKeepsFocusInList(t *testing.T) {
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	// restored 后列表变**空**：这样「有行 ⇒ 焦点可能落在新行按钮上」的干扰消失，
	// 才能真正区分「焦点回列表容器」与「落回 body」（首版用固定 2 行，变异无法命中）。
	var restored atomic.Bool
	if err := page.Route("**/api/trash**", func(route playwright.Route) {
		if route.Request().Method() == "POST" {
			restored.Store(true)
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"success":true}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
			return
		}
		if restored.Load() {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"entries":[],"total":0}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
			return
		}
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusOK),
			Body:    playwright.String(`{"entries":[{"name":"a.mp4","rel":"a.mp4","volume":"demo"},{"name":"b.mp4","rel":"b.mp4","volume":"demo"}],"total":2}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route trash: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user", "**/api/files?*"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"volumes":[{"name":"demo","type":"local","state":"healthy"}],"files":[],"total":0}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/", playwright.PageGotoOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := page.Locator(".nav[data-route=trash]").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("进入回收站: %v", err)
	}
	if err := waitLoc(page, "#v2-trash-body tr:not([data-loading])", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("回收站行未渲染: %v", err)
	}
	btn := page.Locator("#v2-trash-body tr:not([data-loading])").First().Locator("button[data-trash-restore]")
	if err := btn.Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("点恢复: %v", err)
	}
	// 先等「列表已重渲染」的确定信号（恢复后为空 ⇒ 空态出现），再断言焦点。
	if err := waitLoc(page, "#v2-trash-empty-hint", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("恢复后空态未出现（重渲染未完成）: %v", err)
	}
	ok := false
	for i := 0; i < 60; i++ {
		raw, _ := page.Evaluate(`() => {
			const a = document.activeElement;
			if (!a || a === document.body) { return false; }
			const body = document.querySelector('#v2-trash-body');
			if (!body) { return false; }
			const table = body.closest('table');
			return !!(body.contains(a) || (table && (table === a || table.contains(a))));
		}`, nil)
		if v, _ := raw.(bool); v {
			ok = true
			break
		}
		_, _ = page.Evaluate(`() => new Promise(r => requestAnimationFrame(() => setTimeout(r, 50)))`, nil)
	}
	if !ok {
		t.Fatal("恢复完成后焦点应回到列表区域（否则键盘用户要从头 Tab）")
	}
}
