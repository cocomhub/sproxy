// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_pager_announce_e2e_test.go —— 翻页后必须向读屏播报「第几页 / 共多少项」。
//
// 缺陷背景（2026-12-07，人工使用体验 / 无障碍）：翻页后表格整块替换，但焦点仍在按钮上、文档没变 ⇒
// 读屏用户不知道现在是第几页，只能重新从头浏览表格。

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_PagerAnnouncesPageChange(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	// 120 个任务（pageSize=50）⇒ 3 页。
	var rows string
	for i := 0; i < 120; i++ {
		if i > 0 {
			rows += ","
		}
		rows += fmt.Sprintf(`{"id":"t%d","url":"http://example.com/%d.bin","filename":"f%d.bin","status":"completed",`+
			`"volume":"main","updated_at":"2026-01-01T00:00:00Z","total_size":1}`, i, i, i)
	}
	tasksBody := `{"items":[` + rows + `],"tasks":[` + rows + `],"total":120,"offset":0,"limit":50}`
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

	if _, err := page.Goto(baseURL+"/ui/v2/#/console/tasks", playwright.PageGotoOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	// 等**真实行**渲染（分页按钮是静态 HTML，早读会拿到空的分页文案）。
	if err := waitLoc(page, "#v2-cs-tasks tr[data-task-id]", playwright.WaitForSelectorStateVisible, 10000); err != nil {
		t.Fatalf("任务行未渲染: %v", err)
	}
	// 确认第 1 页标签存在（对照组）。
	if txt, err := page.Locator("#v2-cs-tasks-page").TextContent(); err != nil || !strings.Contains(txt, "1") {
		t.Fatalf("首页标签异常: %q (err=%v)", txt, err)
	}
	// 翻到第 2 页 ⇒ #v2-live 播报分页文案。
	if err := page.Locator("#v2-cs-tasks-next").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("点下一页: %v", err)
	}
	// 播报文案含「2」与「页」（i18n pagingText 形如「第 2 / 3 页 · 共 120 项」）。
	// 用轮询求值（不 sleep、不碰已弃用的 Page.WaitForSelector）。
	var live string
	for i := 0; i < 200; i++ {
		txt, err := page.Locator("#v2-live").TextContent()
		if err != nil {
			t.Fatalf("读播报区: %v", err)
		}
		if strings.Contains(txt, "2") && strings.Contains(txt, "页") {
			live = txt
			break
		}
		live = txt
	}
	if !strings.Contains(live, "2") || !strings.Contains(live, "页") {
		t.Fatalf("翻页后应播报分页文案（含页码与「页」），实际 %q", live)
	}
}
