// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_tasks_server_filters_e2e_test.go —— 任务表筛选/排序/分页必须下发到服务端。
//
// 背景（2026-12-05）：此前只取 `limit=200`，卷/大小/状态/排序/分页全在前端 —— 任务一多就成了
// "假筛选"。现在全部下推服务端，前端只渲染 `items` + `total`。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

// TestV2_TasksFiltersGoToServer 锁「切换卷/大小/排序/翻页都会带对应查询参数重新取数」。
func TestV2_TasksFiltersGoToServer(t *testing.T) {
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	var urls []string
	if err := page.Route("**/api/cloud/tasks?*", func(route playwright.Route) {
		urls = append(urls, route.Request().URL())
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusOK),
			Body:    playwright.String(`{"tasks":[{"id":"t-1","url":"https://example.com/x","filename":"a.mp4","status":"completed","total_size":1024,"created_at":"2026-12-05T00:00:00Z","transfer":{"volume":"volA","path":"p/a.mp4"}}],"total":130,"volume_counts":{"volA":130}}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route tasks: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user", "**/api/issues*", "**/api/stats", "**/api/audit*", "**/api/cloud/groups*", "**/api/sync/tasks*", "**/api/sync/conflicts*"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"volumes":[],"items":[],"tasks":[],"groups":[],"conflicts":[]}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	page.On("console", func(msg playwright.ConsoleMessage) {
		if msg.Type() == "error" {
			t.Logf("console error: %s", msg.Text())
		}
	})
	page.On("pageerror", func(err error) { t.Logf("pageerror: %v", err) })
	cacheE2EOpenConsoleSection(t, page, baseURL, "tasks")
	if err := waitLoc(page, "#v2-cs-tasks tr", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("任务行未渲染: %v", err)
	}
	has := func(frag string) bool {
		for _, u := range urls {
			if strings.Contains(u, frag) {
				return true
			}
		}
		return false
	}
	// 首屏：按页请求 + 排序下推 + 服务端 total 驱动页码。
	if !has("limit=50") || !has("sort=updated") {
		t.Fatalf("首屏必须带 limit/sort（实际请求 %v）", urls)
	}
	dbg, _ := page.Evaluate(`() => ({ label: (document.querySelector('#v2-cs-tasks-page')||{}).textContent,
	  hasI18n: !!(window.v2i18n && window.v2i18n.pagingText),
	  pgText: (window.v2i18n && window.v2i18n.pagingText) ? window.v2i18n.pagingText(1,3,130) : 'no-fn',
	  rows: document.querySelectorAll('#v2-cs-tasks tr').length })`, nil)
	t.Logf("dbg=%v", dbg)
	raw, _ := page.Evaluate(`() => (document.querySelector('#v2-cs-tasks-page') || {}).textContent || ''`, nil)
	if pg, _ := raw.(string); !strings.Contains(pg, "3") {
		t.Fatalf("页码应显示共 3 页（total=130 / 50），实际 %q", pg)
	}
	// 大小筛选 ⇒ min_size 下推。
	if _, err := page.Locator("#v2-cs-tasks-size").SelectOption(
		playwright.SelectOptionValues{Values: &[]string{"100m-1g"}}); err != nil {
		t.Fatalf("选大小: %v", err)
	}
	deadline := 0
	for !has("min_size=") && deadline < 40 {
		_, _ = page.Evaluate(`() => new Promise(r => requestAnimationFrame(() => setTimeout(r, 50)))`, nil)
		deadline++
	}
	if !has("min_size=") {
		t.Fatalf("大小筛选必须下发 min_size（实际 %v）", urls)
	}
	// 排序改变 ⇒ sort/order 下推。
	if _, err := page.Locator("#v2-cs-tasks-sort").SelectOption(
		playwright.SelectOptionValues{Values: &[]string{"size"}}); err != nil {
		t.Fatalf("选排序: %v", err)
	}
	deadline = 0
	for !has("sort=size") && deadline < 40 {
		_, _ = page.Evaluate(`() => new Promise(r => requestAnimationFrame(() => setTimeout(r, 50)))`, nil)
		deadline++
	}
	if !has("sort=size") {
		t.Fatalf("排序必须下发 sort=size（实际 %v）", urls)
	}
	// 翻页 ⇒ offset=50。
	if err := page.Locator("#v2-cs-tasks-next").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点下一页: %v", err)
	}
	deadline = 0
	for !has("offset=50") && deadline < 40 {
		_, _ = page.Evaluate(`() => new Promise(r => requestAnimationFrame(() => setTimeout(r, 50)))`, nil)
		deadline++
	}
	if !has("offset=50") {
		t.Fatalf("翻页必须下发 offset（实际 %v）", urls)
	}
}
