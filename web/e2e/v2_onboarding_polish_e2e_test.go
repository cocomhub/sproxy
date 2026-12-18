// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_onboarding_polish_e2e_test.go —— 2026-12-15 空配置实测发现的易用性回归锁：
//  1. 软删确认框不得说「文件将从存储中删除」（默认模式其实是移入回收站、可恢复）；
//  2. 回收站展示名不得带内部 user/ 桶前缀（应与文件页 local-del.txt 同名）。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_DeleteConfirmWordingAndTrashDisplayName(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	routes := map[string]string{
		"**/api/volumes":      `{"volumes":[{"name":"default","type":"local","state":"healthy"}]}`,
		"**/api/volumes/user": `{"volumes":[]}`,
		"**/api/files?*":      `{"files":[{"name":"demo.txt","size":1,"is_dir":false,"checksum":"abc","mod_time":"2026-12-15T00:00:00Z"}],"total":1}`,
		"**/api/ui/prefs":     `{"prefs":{}}`,
		"**/api/quota":        `{}`,
		"**/api/trash":        `{"entries":[{"trash_rel":"trash/x.__deleted__1","name":"user/dir/a.txt","volume":"default"}],"total":1}`,
	}
	for pat, body := range routes {
		routePath, respBody := pat, body
		if err := page.Route(routePath, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(respBody),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/#/files", playwright.PageGotoOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("导航 files: %v", err)
	}
	// 等到**数据行**出现：`tr:not([data-loading])` 排除 dom.js 的「加载中…」占位行
	// （占位行也在 tbody 里，直接等 `tr` 会在 CI 负载下先命中它，见 dom.js:147-148）。
	if err := waitLoc(page, "#v2-file-body tr:not([data-loading])", playwright.WaitForSelectorStateVisible, 10000); err != nil {
		t.Fatalf("文件行未渲染: %v", err)
	}
	if err := page.Locator("#v2-file-body tr:not([data-loading])").First().Locator("button:has-text(\"删除\")").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("点删除: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("确认框未出现: %v", err)
	}
	msg, _ := page.Locator("#v2-confirm-msg").InnerText()
	if !strings.Contains(msg, "回收站") || strings.Contains(msg, "将从存储中删除") {
		t.Fatalf("软删确认文案必须说明「移入回收站（可恢复）」，实际：%q", msg)
	}
	if err := page.Locator("#v2-confirm [data-act=cancel]").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("取消删除: %v", err)
	}

	if _, err := page.Goto(baseURL+"/ui/v2/#/trash", playwright.PageGotoOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("导航 trash: %v", err)
	}
	// 同上：必须排除「加载中…」占位行，否则会把占位文案当成回收站数据读走（历史 flake）。
	if err := waitLoc(page, "#v2-trash-body tr:not([data-loading])", playwright.WaitForSelectorStateVisible, 10000); err != nil {
		t.Fatalf("回收站行未渲染: %v", err)
	}
	txt, _ := page.Locator("#v2-trash-body").InnerText()
	if !strings.Contains(txt, "dir/a.txt") || strings.Contains(txt, "user/dir/a.txt") {
		t.Fatalf("回收站展示名应去掉内部 user/ 前缀，实际：%q", txt)
	}
}
