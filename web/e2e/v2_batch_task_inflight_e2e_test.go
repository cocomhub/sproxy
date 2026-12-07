// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_batch_task_inflight_e2e_test.go —— 批量任务动作（重试所选 / 取消所选）必须防连点。
//
// 缺陷背景（2026-12-07，人工使用体验）：批量动作是**多次写请求**。连点会跑两遍：第二批面对的是
// 「已重试/已取消」的任务 ⇒ 逐项报错被当成「假失败」（第一次其实成功了）。

import (
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_BatchRetryIgnoresDoubleClick(t *testing.T) {
	t.Parallel()
	var batches int32
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	task := `{"id":"t1","url":"http://example.com/a.bin","filename":"a.bin","status":"failed",` +
		`"volume":"main","updated_at":"2026-01-01T00:00:00Z","total_size":1024}`
	tasksBody := `{"items":[` + task + `],"tasks":[` + task + `],"total":1,"offset":0,"limit":50}`
	for _, pat := range []string{"**/api/cloud/tasks?*", "**/api/cloud/tasks"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(tasksBody),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}
	release := make(chan struct{})
	if err := page.Route("**/api/cloud/tasks/actions/batch", func(route playwright.Route) {
		atomic.AddInt32(&batches, 1)
		<-release
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusOK),
			Body:    playwright.String(`{"results":[{"id":"t1","ok":true}]}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route batch: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user", "**/api/ui/prefs", "**/api/stats", "**/api/issues**"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"volumes":[],"prefs":{},"stats":{},"items":[],"total":0}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/#/console/tasks", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	// 勾选第一行任务（工具条的批量按钮才会启用）。
	if err := waitLoc(page, "#v2-cs-tasks tr input.cb", playwright.WaitForSelectorStateVisible, 10000); err != nil {
		t.Fatalf("任务勾选框未渲染: %v", err)
	}
	if err := page.Locator("#v2-cs-tasks tr input.cb").First().Check(
		playwright.LocatorCheckOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("勾选任务: %v", err)
	}
	btn := page.Locator("#v2-cs-tasks-retry")
	if err := waitLoc(page, "#v2-cs-tasks-retry:not([disabled])", playwright.WaitForSelectorStateVisible, 6000); err != nil {
		t.Fatalf("批量重试按钮未启用: %v", err)
	}
	if err := btn.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("首次点击: %v", err)
	}
	if dis, err := btn.IsDisabled(); err != nil || !dis {
		t.Fatalf("在途期间批量重试按钮应 disabled（err=%v）", err)
	}
	for i := 0; i < 2; i++ {
		_ = btn.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(1500), Force: playwright.Bool(true)})
	}
	close(release)
	waitTextVisible(t, page, "#v2-toasts", "批量重试", 8000)
	if n := atomic.LoadInt32(&batches); n != 1 {
		t.Fatalf("连点只应发出 1 次批量重试请求，实际 %d 次", n)
	}
}
