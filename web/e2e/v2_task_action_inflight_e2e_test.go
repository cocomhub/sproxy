// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_task_action_inflight_e2e_test.go —— 任务行动作按钮（取消/重试/删除…）必须防连点。
//
// 缺陷背景（2026-12-07，人工使用体验）：点下去按钮不禁用、也没有进行中提示 ⇒ 慢网络连点，
// 第二次通常失败（已取消/已不存在）⇒ toast 报「操作失败」，但第一次其实成功了（假失败）。
// 渲染层 `cloud-table.js` 是传输页与控制台共用的 ⇒ 一处接线两个页面都受保护。

import (
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_TaskCancelIgnoresDoubleClick(t *testing.T) {
	t.Parallel()
	var posts int32
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	task := `{"id":"t1","url":"http://example.com/a.bin","filename":"a.bin","status":"downloading",` +
		`"volume":"main","updated_at":"2026-01-01T00:00:00Z","total_size":1024,"downloaded_size":512}`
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
	// 取消请求：channel 卡住响应，「在途」窗口由测试确定性控制（不 sleep）。
	release := make(chan struct{})
	if err := page.Route("**/api/cloud/tasks/t1/cancel", func(route playwright.Route) {
		atomic.AddInt32(&posts, 1)
		<-release
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"ok":true}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route cancel: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user", "**/api/ui/prefs", "**/api/stats", "**/api/sync/tasks", "**/api/sync/conflicts"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"volumes":[],"prefs":{},"stats":{},"tasks":[],"items":[],"total":0}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/#/transfer", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	sel := "#v2-tf-body tr button"
	if err := waitLoc(page, sel, playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("任务行动作按钮未渲染: %v", err)
	}
	var btn playwright.Locator
	// 找到「取消」按钮（服务端无 plan 时前端渲染通用动作）。
	cnt, err := page.Locator(sel).Count()
	if err != nil {
		t.Fatalf("Count: %v", err)
	}
	for i := 0; i < cnt; i++ {
		b := page.Locator(sel).Nth(i)
		if txt, _ := b.TextContent(); txt == "取消" {
			btn = b
			break
		}
	}
	if btn == nil {
		t.Fatalf("未找到「取消」按钮（实际按钮数 %d）", cnt)
	}
	if err := btn.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("首次点击: %v", err)
	}
	if dis, err := btn.IsDisabled(); err != nil || !dis {
		t.Fatalf("在途期间动作按钮应 disabled（err=%v）", err)
	}
	for i := 0; i < 2; i++ {
		_ = btn.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(1500), Force: playwright.Bool(true)})
	}
	close(release)
	waitTextVisible(t, page, "#v2-toasts", "已执行", 8000)
	if n := atomic.LoadInt32(&posts); n != 1 {
		t.Fatalf("连点只应发出 1 次取消请求，实际 %d 次", n)
	}
}
