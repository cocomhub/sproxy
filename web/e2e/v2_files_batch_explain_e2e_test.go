// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_files_batch_explain_e2e_test.go —— 文件页批量按钮置灰时必须说明原因。
//
// 缺陷背景（2026-12-07，人工使用体验）：三个批量按钮（删除/重命名/归档）在未选中任何文件时只是置灰，
// 界面上没有说明 —— 用户不知道"要先勾选"，也不知道可以用表头复选框全选。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_FilesBatchButtonsExplainWhyDisabled(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	body := `{"files":[{"name":"a.mp4","size":1,"is_dir":false,"mod_time":1700000000000000000,"checksum":"c1"}],"total":1}`
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user", "**/api/ui/prefs"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"volumes":[],"prefs":{}}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/#/files", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("文件行未渲染: %v", err)
	}
	// 未选中 ⇒ 三个批量按钮都禁用，且 title 说明原因。
	for _, id := range []string{"#v2-batch-delete", "#v2-batch-rename", "#v2-batch-archive"} {
		if dis, err := page.Locator(id).IsDisabled(); err != nil || !dis {
			t.Fatalf("%s 未选中时应禁用（err=%v）", id, err)
		}
		title, err := page.Locator(id).GetAttribute("title")
		if err != nil {
			t.Fatalf("读 %s title: %v", id, err)
		}
		if !strings.Contains(title, "先勾选文件") {
			t.Fatalf("%s 未选中时 title 应说明先勾选文件，实际 %q", id, title)
		}
	}
	// 勾选后 ⇒ 可用且 title 被清除（不留过期解释）。
	if err := page.Locator("#v2-file-body tr input.cb").First().Check(
		playwright.LocatorCheckOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("勾选文件: %v", err)
	}
	if dis, err := page.Locator("#v2-batch-delete").IsDisabled(); err != nil || dis {
		t.Fatalf("勾选后批量删除应可用（err=%v）", err)
	}
	if title, err := page.Locator("#v2-batch-delete").GetAttribute("title"); err != nil || title != "" {
		t.Fatalf("可用后应清除 title（避免过期解释），实际 %q（err=%v）", title, err)
	}
}
