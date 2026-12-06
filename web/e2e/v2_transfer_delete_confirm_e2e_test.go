// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_transfer_delete_confirm_e2e_test.go —— 删除同步任务期间对话框保持打开（confirmDo 间接层）。
//
// 缺陷背景（2026-12-05）：三个 `confirmDo(...)` 调用点的**回调**不返回 Promise（且 `confirmDo` 本身也丢弃
// 了 `v2confirm` 的返回值）⇒ 点「删除」框秒关，请求在途时毫无反馈、可重复提交。
// 决定框开关的是**回调返回值**（confirm.js 见 Promise 才保持打开）。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

// TestV2_DeleteSyncTaskKeepsDialogOpen 锁「删除同步任务请求在途时对话框可见且 Ok 禁用」。
func TestV2_DeleteSyncTaskKeepsDialogOpen(t *testing.T) {
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	if err := page.Route("**/api/sync/tasks**", func(route playwright.Route) {
		if route.Request().Method() == "DELETE" {
			_, _ = page.Evaluate(`() => new Promise(r => setTimeout(r, 300))`, nil)
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"success":true}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
			return
		}
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusOK),
			Body:    playwright.String(`{"tasks":[{"id":"sync-1","status":"completed","src":"/a","remote":"demo","dst":"/b"}]}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route sync tasks: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user", "**/api/cloud/tasks*", "**/api/cloud/groups*", "**/api/sync/conflicts*"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"volumes":[],"tasks":[],"groups":[],"conflicts":[]}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := page.Locator(".nav[data-route=transfer]").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("进入传输页: %v", err)
	}
	if err := waitLoc(page, "#v2-sync-body tr", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("同步任务行未渲染: %v", err)
	}
	del := page.Locator("#v2-sync-body tr").First().Locator("button",
		playwright.LocatorLocatorOptions{HasText: "删除"})
	if err := del.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点删除: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("确认框未出现: %v", err)
	}
	if err := page.Locator("#v2-confirm [data-act=ok]").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点确定: %v", err)
	}
	// 300ms 窗口内：对话框必须仍可见、Ok 必须禁用。
	ok := false
	for i := 0; i < 20; i++ {
		v, _ := page.Locator("#v2-confirm").IsVisible()
		d, _ := page.Locator("#v2-confirm [data-act=ok]").IsDisabled()
		if v && d {
			ok = true
			break
		}
		_, _ = page.Evaluate(`() => new Promise(r => requestAnimationFrame(() => setTimeout(r, 20)))`, nil)
	}
	if !ok {
		t.Fatal("删除同步任务请求在途时对话框应保持打开且 Ok 禁用（confirmDo 的**回调**必须返回 Promise）")
	}
}
