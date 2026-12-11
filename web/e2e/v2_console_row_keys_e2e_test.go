// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_console_row_keys_e2e_test.go —— 控制台任务表也要支持行导航键（j / k / x / Enter）。
//
// 缺陷背景（2026-12-07，键盘体验）：此前只有文件页支持 j/k/x；任务表只能 Tab（50 行 × 3~4 个按钮
// = 上百次 Tab），键盘用户几乎无法操作。

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_ConsoleTaskRowKeys(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	rows := ""
	for i := 0; i < 3; i++ {
		if i > 0 {
			rows += ","
		}
		rows += fmt.Sprintf(`{"id":"t%d","url":"http://example.com/%d.bin","filename":"f%d.bin","status":"completed",`+
			`"volume":"main","updated_at":"2026-01-01T00:00:00Z","total_size":1}`, i, i, i)
	}
	tasksBody := `{"items":[` + rows + `],"tasks":[` + rows + `],"total":3,"offset":0,"limit":50}`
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
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user", "**/api/ui/prefs", "**/api/stats", "**/api/issues**", "**/api/cloud/tasks/t*"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"volumes":[],"prefs":{},"stats":{},"items":[],"total":0,"id":"t0"}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/#/transfer", playwright.PageGotoOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-tasks tr[data-task-id]", playwright.WaitForSelectorStateVisible, 10000); err != nil {
		t.Fatalf("任务行未渲染: %v", err)
	}
	// ① j ⇒ 行光标落在第 1 行并播报。
	if err := page.Keyboard().Press("j"); err != nil {
		t.Fatalf("按 j: %v", err)
	}
	live, err := page.Locator("#v2-live").TextContent()
	if err != nil {
		t.Fatalf("读播报: %v", err)
	}
	if !strings.Contains(live, "第 1 行") || !strings.Contains(live, "t0") {
		t.Fatalf("按 j 应播报「第 1 行：t0」，实际 %q", live)
	}
	// ② 再按 j ⇒ 第 2 行。
	if jerr := page.Keyboard().Press("j"); jerr != nil {
		t.Fatalf("再按 j: %v", jerr)
	}
	live2, _ := page.Locator("#v2-live").TextContent()
	if !strings.Contains(live2, "第 2 行") || !strings.Contains(live2, "t1") {
		t.Fatalf("再按 j 应播报「第 2 行：t1」，实际 %q", live2)
	}
	// ③ x ⇒ 勾选当前行（第 2 行）。
	if xerr := page.Keyboard().Press("x"); xerr != nil {
		t.Fatalf("按 x: %v", xerr)
	}
	checked, cerr := page.Locator("#v2-cs-tasks tr:not([data-loading])").Nth(1).Locator("input.cb").IsChecked()
	if cerr != nil {
		t.Fatalf("读勾选: %v", cerr)
	}
	if !checked {
		t.Fatalf("按 x 应勾选当前行")
	}
	// ④ Enter ⇒ 打开当前行详情（详情面板出现）。
	if err := page.Keyboard().Press("Enter"); err != nil {
		t.Fatalf("按 Enter: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-tasks-detail:not([hidden])", playwright.WaitForSelectorStateVisible, 6000); err != nil {
		t.Fatalf("Enter 应打开当前行详情（#v2-cs-tasks-detail）: %v", err)
	}
}
