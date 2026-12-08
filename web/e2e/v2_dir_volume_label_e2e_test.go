// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_dir_volume_label_e2e_test.go —— 目录行的「卷」列不能显示「—」。
//
// 缺陷背景（2026-12-07，人工使用体验）：服务端**目录条目不带 volume**（聚合视图下是可跨卷的逻辑目录；
// 单卷视图下省略该字段）⇒ 行里卷列显示「—」，用户以为"卷未知/丢了"。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_DirRowShowsVolumeNotDash(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	// 两个卷 ⇒ 默认「全部卷」（聚合视图）；目录条目**不带** volume。
	vols := `{"volumes":[{"name":"alpha","type":"local","mode":"rw","capacity":0,"usage":0,"usage_known":true,"state":"healthy"},` +
		`{"name":"beta","type":"local","mode":"rw","capacity":0,"usage":0,"usage_known":true,"state":"healthy"}]}`
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user"} {
		body := vols
		if pat == "**/api/volumes/user" {
			body = `{"volumes":[]}`
		}
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}
	filesBody := `{"files":[{"name":"d1","size":0,"is_dir":true,"mod_time":1700000000000000000,"checksum":""}],"total":1}`
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(filesBody),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	if err := page.Route("**/api/ui/prefs", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"prefs":{}}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route prefs: %v", err)
	}

	if _, err := page.Goto(baseURL+"/ui/v2/#/files", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("文件行未渲染: %v", err)
	}
	// 聚合视图：目录行卷列 = 「跨卷」+ 解释（不是「—」）。
	cell := page.Locator("#v2-file-body tr").First().Locator("td[data-label=卷]")
	text, err := cell.TextContent()
	if err != nil {
		t.Fatalf("读卷列: %v", err)
	}
	if strings.TrimSpace(text) == "—" {
		t.Fatalf("目录行的卷列不得显示「—」（语义不明）")
	}
	if !strings.Contains(text, "跨卷") {
		t.Fatalf("聚合视图下目录行应显示「跨卷」，实际 %q", text)
	}
	title, err := cell.GetAttribute("title")
	if err != nil || !strings.Contains(title, "多个卷") {
		t.Fatalf("「跨卷」应带解释（含「多个卷」），实际 %q（err=%v）", title, err)
	}

	// 选定单卷：目录行的卷列应显示**该卷名**（而不是「—」/「跨卷」）。
	if _, serr := page.Locator("#v2-volume").SelectOption(playwright.SelectOptionValues{Values: playwright.StringSlice("alpha")}); serr != nil {
		t.Fatalf("选择卷 alpha: %v", serr)
	}
	if werr := waitLoc(page, "#v2-file-body tr", playwright.WaitForSelectorStateVisible, 8000); werr != nil {
		t.Fatalf("切换卷后列表未渲染: %v", werr)
	}
	cell2 := page.Locator("#v2-file-body tr").First().Locator("td[data-label=卷]")
	text2, terr := cell2.TextContent()
	if terr != nil {
		t.Fatalf("读卷列(单卷): %v", terr)
	}
	if !strings.Contains(text2, "alpha") {
		t.Fatalf("单卷视图下目录行应显示卷名 alpha，实际 %q", text2)
	}
}
