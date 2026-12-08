// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_checksum_column_e2e_test.go —— 「校验」列必须说人话（已登记/未登记），不能只显示「有 / —」。
//
// 缺陷背景（2026-12-07，人工使用体验）：列里只有「有」/「—」，用户无法判断「—」是"校验失败"、
// "还没校验" 还是 "服务端没登记校验和"（后者不影响下载，只是秒传/去重不生效）。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_ChecksumColumnSpeaksPlainly(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	body := `{"files":[` +
		`{"name":"has.mp4","size":1,"is_dir":false,"mod_time":1700000000000000000,"checksum":"c1"},` +
		`{"name":"none.mp4","size":1,"is_dir":false,"mod_time":1700000000000000000,"checksum":""}` +
		`],"total":2}`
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
	// 有校验和 ⇒ 「已登记」。
	hasRow := page.Locator("#v2-file-body tr", playwright.PageLocatorOptions{HasText: "has.mp4"})
	hasText, err := hasRow.TextContent()
	if err != nil {
		t.Fatalf("读 has 行: %v", err)
	}
	if !strings.Contains(hasText, "已登记") {
		t.Fatalf("有校验和时应显示「已登记」: %q", hasText)
	}
	// 无校验和 ⇒ 「未登记」+ title 说明（不能只是「—」）。
	cellLoc := page.Locator("#v2-file-body tr", playwright.PageLocatorOptions{HasText: "none.mp4"}).
		Locator("td[data-label=校验]")
	cellText, err := cellLoc.TextContent()
	if err != nil {
		t.Fatalf("读 none 行校验列: %v", err)
	}
	if strings.TrimSpace(cellText) == "—" {
		t.Fatalf("无校验和时不得只显示「—」（语义不清）")
	}
	if !strings.Contains(cellText, "未登记") {
		t.Fatalf("无校验和时应显示「未登记」，实际 %q", cellText)
	}
	title, err := cellLoc.GetAttribute("title")
	if err != nil || !strings.Contains(title, "秒传") {
		t.Fatalf("未登记应带说明（含「秒传」），实际 %q（err=%v）", title, err)
	}
}
