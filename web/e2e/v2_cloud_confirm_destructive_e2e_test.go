// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_cloud_confirm_destructive_e2e_test.go —— 云端任务的「确认覆盖写入」期间对话框保持打开。
//
// 缺陷背景（2026-12-05）：`cloud-table.js` 的 `confirmDestructive` 丢弃 `v2confirm` 返回值，且调用点的
// 回调不返回 `perform(...)` ⇒ 点确认后框秒关，覆盖写/删除在途毫无反馈（第三个「确认包装」漏网）。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

// TestV2_CloudDestructiveConfirmKeepsDialogOpen 锁「覆盖写入请求在途时对话框可见且 Ok 禁用」。
func TestV2_CloudDestructiveConfirmKeepsDialogOpen(t *testing.T) {
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	// 任务带 plan 动作（服务端下发的可用动作），其中「覆盖写入」是破坏性动作。
	tasksBody := `{"tasks":[{"id":"t-1","url":"https://example.com/x","filename":"dup.mp4","status":"completed","total_size":1024,"created_at":"2026-12-05T00:00:00Z",` +
		`"actions":[{"action":"retry_transfer_overwrite","label":"覆盖写入"}]}],"total":1}`
	if err := page.Route("**/api/cloud/tasks?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(tasksBody),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route tasks: %v", err)
	}
	// 动作请求挂 300ms，留出"框应仍打开"的窗口。
	if err := page.Route("**/api/cloud/tasks/*/actions", func(route playwright.Route) {
		_, _ = page.Evaluate(`() => new Promise(r => setTimeout(r, 300))`, nil)
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"id":"t-1","status":"completed"}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route actions: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user", "**/api/sync/tasks*", "**/api/cloud/groups*", "**/api/sync/conflicts*"} {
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
	if err := waitLoc(page, "#v2-tf-body tr", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("任务行未渲染: %v", err)
	}
	btn := page.Locator("[data-plan-action=retry_transfer_overwrite]")
	if err := btn.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点覆盖写入: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("确认框未出现: %v", err)
	}
	if err := page.Locator("#v2-confirm [data-act=ok]").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点确定: %v", err)
	}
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
		t.Fatal("覆盖写入在途时对话框应保持打开且 Ok 禁用（confirmDestructive 的回调必须返回 perform(...)）")
	}
}
