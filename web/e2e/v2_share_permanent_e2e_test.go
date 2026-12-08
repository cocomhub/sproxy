// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_share_permanent_e2e_test.go —— 没有过期时间的分享必须显示「永久」，不能显示「—」。
//
// 缺陷背景（2026-12-07，人工使用体验）：分享行写的是「有效期 <expires_at 或 —>」，
// 无过期时间（= 永久有效）时显示「—」，与「信息缺失/未知」无法区分。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_ShareWithoutExpiryShowsPermanent(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	fileBody := `{"files":[{"name":"a.mp4","size":1,"is_dir":false,"mod_time":1700000000,"checksum":"c1"}],"total":1}`
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(fileBody),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	// 分享：无 expires_at（= 永久），一次下载。
	shares := `{"shares":[{"token":"tok1","filename":"a.mp4","expires_at":"","downloads":0,"one_time":false}]}`
	if err := page.Route("**/api/shares*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(shares),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route shares: %v", err)
	}
	for _, pat := range []string{"**/api/files/meta*", "**/api/versions*", "**/api/volumes", "**/api/volumes/user", "**/api/ui/prefs"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"meta":{},"versions":[],"volumes":[],"prefs":{},"extra":{},"stored":{}}`),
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
	if err := page.Locator("#v2-file-body tr").First().Locator("button[data-action=detail]").Click(
		playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("打开详情: %v", err)
	}
	if err := page.Locator("[data-drtab=share]").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("切到分享分区: %v", err)
	}
	// 分享行在 #v2-share-list 里（.ver-row）。
	if err := waitLoc(page, "#v2-share-list .ver-row", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("分享行未渲染: %v", err)
	}
	txt, err := page.Locator("#v2-share-list .ver-row").First().TextContent()
	if err != nil {
		t.Fatalf("读分享行: %v", err)
	}
	if !strings.Contains(txt, "永久") {
		t.Fatalf("无过期时间的分享应显示「永久」: %q", txt)
	}
	if strings.Contains(txt, "有效期 —") {
		t.Fatalf("不得用「—」表示永久有效（与未知无法区分）: %q", txt)
	}
}
