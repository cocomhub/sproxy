// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_tasks_cross_page_selection_e2e_test.go —— 任务选择跨页保留（真实浏览器）。
//
// 缺陷背景（2026-12-06）：分页上移到服务端后，每次 loadTasks 都清空选择 ⇒ 勾选后翻页，
// 选择静默消失，批量操作少作用于几条。

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_TaskSelectionSurvivesPaging(t *testing.T) {
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	const total = 130
	mk := func(off int) string {
		var b strings.Builder
		fmt.Fprintf(&b, `{"total":%d,"volume_counts":{},"tasks":[`, total)
		n := 50
		if total-off < n {
			n = total - off
		}
		for i := 0; i < n; i++ {
			if i > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, `{"id":"t-%03d","url":"https://example.com/%03d","filename":"f-%03d.mp4","status":"failed","total_size":1024,"created_at":"2026-12-05T00:00:00Z"}`, off+i, off+i, off+i)
		}
		b.WriteString(`]}`)
		return b.String()
	}
	if err := page.Route("**/api/cloud/tasks?*", func(route playwright.Route) {
		off := 0
		u := route.Request().URL()
		if i := strings.Index(u, "offset="); i >= 0 {
			fmt.Sscanf(u[i:], "offset=%d", &off)
		}
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(mk(off)),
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

	cacheE2EOpenConsoleSection(t, page, baseURL, "tasks")
	if err := waitLoc(page, "#v2-cs-tasks tr:not([data-loading])", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("任务行未渲染: %v", err)
	}
	// 勾选第一行 ⇒ 选择条显示「已选 1 项」。
	if err := page.Locator("#v2-cs-tasks tr:not([data-loading])").First().Locator("input.cb").Check(); err != nil {
		t.Fatalf("勾选: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-tasks-sel", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("选择条未出现: %v", err)
	}
	// 翻页 ⇒ 选择必须保留（已选 1 项仍可见，且「重试所选」可用）。
	if err := page.Locator("#v2-cs-tasks-next").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("翻页: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-tasks tr:not([data-loading])", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("第二页未渲染: %v", err)
	}
	raw, _ := page.Evaluate(`() => ({
		label: (document.querySelector('#v2-cs-tasks-sel') || {}).textContent || '',
		hidden: !!(document.querySelector('#v2-cs-tasks-sel') || {}).hidden,
		retryDisabled: !!(document.querySelector('#v2-cs-tasks-retry') || {}).disabled
	})`, nil)
	m, _ := raw.(map[string]any)
	if hidden, _ := m["hidden"].(bool); hidden {
		t.Fatal("翻页后选择条消失了（选择被静默清空）")
	}
	if label, _ := m["label"].(string); !strings.Contains(label, "1") {
		t.Fatalf("翻页后应仍显示「已选 1 项」，实际 %q", label)
	}
	if d, _ := m["retryDisabled"].(bool); d {
		t.Fatal("翻页后「重试所选」应仍可用（选择跨页保留）")
	}
	// 「清空选择」⇒ 选择条隐藏。
	if err := page.Locator("#v2-cs-tasks-sel-clear").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("清空选择: %v", err)
	}
	raw2, _ := page.Evaluate(`() => (document.querySelector('#v2-cs-tasks-sel') || {}).hidden`, nil)
	if h, _ := raw2.(bool); !h {
		t.Fatal("清空选择后选择条应隐藏")
	}
}
