// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_task_size_unknown_e2e_test.go —— 未知大小的任务必须显示「未知」，不能显示「0 B」。
//
// 缺陷背景（2026-12-07，人工使用体验）：服务端 `TotalSize<=0` 表示**大小未知**（还没拿到响应头），
// 而任务表直接 `formatSize(total_size)` ⇒ 显示「0 B」，用户会以为文件是空的
// （服务端的大小区间过滤也把 ≤0 当未知，UI 与语义不一致）。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_TaskUnknownSizeShowsUnknown(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	task := `{"id":"t1","url":"http://example.com/a.bin","filename":"a.bin","status":"pending",` +
		`"volume":"main","updated_at":"2026-01-01T00:00:00Z","total_size":0}`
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
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user", "**/api/ui/prefs", "**/api/stats", "**/api/sync/tasks", "**/api/sync/conflicts"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"volumes":[],"prefs":{},"stats":{},"items":[],"tasks":[],"total":0}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/#/transfer", playwright.PageGotoOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-tasks tr:not([data-loading])", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("任务行未渲染: %v", err)
	}
	rowText, err := page.Locator("#v2-cs-tasks tr td[data-label=大小]").First().TextContent()
	if err != nil {
		t.Fatalf("读大小单元格: %v", err)
	}
	if strings.TrimSpace(rowText) == "0 B" {
		t.Fatalf("未知大小被显示成「0 B」（应显示「未知」）")
	}
	if !strings.Contains(rowText, "未知") {
		t.Fatalf("未知大小的任务应显示「未知」，实际 %q", rowText)
	}
}
