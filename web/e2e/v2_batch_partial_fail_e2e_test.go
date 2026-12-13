// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_batch_partial_fail_e2e_test.go —— 批量任务动作部分失败必须说清「哪一项 + 原因」
// （2026-12-13 实测：此前只有「已处理 1/2 个任务（首个原因）」，看不出是哪一条失败）。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_BatchRetryPartialFailureNamesFailingTask(t *testing.T) {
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
		{"id":"cloud-A","url":"https://example.com/a.bin","filename":"a.bin","status":"failed","total_size":1,"downloaded":0,
		 "created_at":"2026-12-11T22:11:20Z","updated_at":"2026-12-11T22:11:21Z"},
		{"id":"cloud-B","url":"https://example.com/b.bin","filename":"b.bin","status":"failed","total_size":1,"downloaded":0,
		 "created_at":"2026-12-11T22:11:20Z","updated_at":"2026-12-11T22:11:21Z"}],
		"total":2,"page":1}`
	if err := page.Route("**/api/cloud/tasks?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(tasks),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route tasks: %v", err)
	}
	// 批量动作：一条成功、一条失败（服务端 `results[]` 带 task_id）。
	if err := page.Route("**/api/cloud/tasks/actions/batch", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK),
			Body: playwright.String(`{"success":false,"action":"retry_download","succeeded":1,"failed":1,
				"results":[{"task_id":"cloud-A","ok":true},{"task_id":"cloud-B","ok":false,"error":"状态不允许重试"}]}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route batch: %v", err)
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/transfer"); err != nil {
		t.Fatalf("打开传输页: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-tasks tr[data-task-id=\"cloud-A\"] .cb", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("任务行未渲染: %v", err)
	}
	if _, err := page.Evaluate(`() => {
		document.querySelectorAll('#v2-cs-tasks tr[data-task-id] .cb').forEach((c) => { if (!c.checked) { c.click(); } });
		return true;
	}`, nil); err != nil {
		t.Fatalf("勾选: %v", err)
	}
	if err := page.Locator("#v2-cs-tasks-retry").Click(); err != nil {
		t.Fatalf("点重试所选: %v", err)
	}
	// 断言 toast 同时含「哪一项」（cloud-B）与「原因」，且保留既有「已处理 x/y 个任务」口径。
	if werr := waitEval(page, `() => {
		const t = document.getElementById('v2-toasts');
		const txt = t ? (t.textContent || '') : '';
		return txt.indexOf('已处理 1/2 个任务') >= 0 && txt.indexOf('cloud-B') >= 0 &&
			txt.indexOf('状态不允许重试') >= 0;
	}`); werr != nil {
		m, _ := page.Evaluate(`() => (document.getElementById('v2-toasts') || {}).textContent`, nil)
		t.Fatalf("部分失败必须说清哪一项 + 原因（实际 %v）: %v", m, werr)
	}
}
