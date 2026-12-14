// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_task_detail_ttl_e2e_test.go —— 任务详情必须给出「记录保留至」（服务端 expires_at）。
// 2026-12-13 实测：详情里只有「产物保留（按保留期自动清理）」，用户无法知道还剩多久。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_TaskDetailShowsRecordTTL(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	tasks := `{"tasks":[
		{"id":"cloud-ttl","url":"https://example.com/a.bin","filename":"a.bin","status":"failed","total_size":-1,"downloaded":0,
		 "created_at":"2026-12-11T22:11:20Z","updated_at":"2026-12-14T00:55:18Z","expires_at":"2026-12-21T00:55:18Z"}],
		"total":1,"page":1}`
	if err := page.Route("**/api/cloud/tasks?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(tasks),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route tasks: %v", err)
	}
	if err := page.Route("**/api/cloud/tasks/cloud-ttl", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK),
			Body: playwright.String(`{"id":"cloud-ttl","url":"https://example.com/a.bin","filename":"a.bin","status":"failed",
				"total_size":-1,"downloaded":0,"created_at":"2026-12-11T22:11:20Z","updated_at":"2026-12-14T00:55:18Z",
				"expires_at":"2026-12-21T00:55:18Z"}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route task: %v", err)
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/transfer"); err != nil {
		t.Fatalf("打开传输页: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-tasks tr[data-task-id=\"cloud-ttl\"]", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("任务行未渲染: %v", err)
	}
	if err := page.Locator("#v2-cs-tasks tr[data-task-id=\"cloud-ttl\"] button").Filter(playwright.LocatorFilterOptions{HasText: "详情"}).First().Click(); err != nil {
		t.Fatalf("点详情: %v", err)
	}
	// 断言「记录保留至」+ 具体时间（不是占位 '-'）
	if err := waitEval(page, `() => {
		const d = document.getElementById('v2-cs-tasks-detail');
		const t = d ? (d.textContent || '').replace(/\s+/g, '') : '';
		return t.indexOf('记录保留至2026-12-21') >= 0;
	}`); err != nil {
		v, _ := page.Evaluate(`() => { const d = document.getElementById('v2-cs-tasks-detail'); const t = (d && d.textContent) || ''; const i = t.indexOf('记录保留至'); return i < 0 ? '(no field)' : t.slice(i, i + 30); }`, nil)
		t.Fatalf("详情应显示记录保留至 + 时间（实际 %v）: %v", v, err)
	}
}
