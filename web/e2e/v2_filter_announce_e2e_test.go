// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_filter_announce_e2e_test.go —— 改筛选/排序后必须向读屏播报结果。
//
// 缺陷背景（2026-12-07，人工使用体验 / 无障碍）：改筛选后表格整块替换并回到第 1 页，但**焦点在下拉上、
// 文档没变**；若总条数恰好没变（或用户改的是排序），分页指纹判据不会触发 ⇒ 读屏用户听不到任何反馈。

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_FilterChangeAnnouncesResult(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	// 两个任务（不足一页 ⇒ 分页指纹恒定，必须靠筛选播报）。
	rows := ""
	for i := 0; i < 2; i++ {
		if i > 0 {
			rows += ","
		}
		rows += fmt.Sprintf(`{"id":"t%d","url":"http://example.com/%d.bin","filename":"f%d.bin","status":"failed",`+
			`"volume":"main","updated_at":"2026-01-01T00:00:00Z","total_size":1}`, i, i, i)
	}
	tasksBody := `{"items":[` + rows + `],"tasks":[` + rows + `],"total":2,"offset":0,"limit":50}`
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
	if err := waitLoc(page, "#v2-cs-tasks-status", playwright.WaitForSelectorStateVisible, 10000); err != nil {
		t.Fatalf("筛选控件未渲染: %v", err)
	}
	// 改状态筛选 ⇒ 新数据回来后播报「筛选已应用：…」。
	if _, err := page.Locator("#v2-cs-tasks-status").SelectOption(
		playwright.SelectOptionValues{Values: playwright.StringSlice("failed")}); err != nil {
		t.Fatalf("选择状态筛选: %v", err)
	}
	var live string
	for i := 0; i < 200; i++ {
		txt, err := page.Locator("#v2-live").TextContent()
		if err != nil {
			t.Fatalf("读播报区: %v", err)
		}
		live = txt
		if strings.Contains(txt, "筛选已应用") {
			break
		}
	}
	if !strings.Contains(live, "筛选已应用") {
		t.Fatalf("改筛选后应播报「筛选已应用：…」，实际 %q", live)
	}
}
