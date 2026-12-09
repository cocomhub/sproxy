// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_preview_announce_e2e_test.go —— 预览里按 ←/→ 切换文件必须向读屏播报「第 i / n 个：文件名」。
//
// 缺陷背景（2026-12-07，人工使用体验 / 无障碍）：切换只替换画面与标题，焦点仍在按钮上 ⇒
// 读屏用户不知道换到了哪个文件、还剩几张（aria-labelledby 变了但 AT 不会重新朗读）。

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_PreviewNavigationAnnouncesFile(t *testing.T) {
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
		rows += fmt.Sprintf(`{"name":"p%d.png","size":1,"is_dir":false,"mod_time":1700000000000000000,"checksum":"c%d"}`, i, i)
	}
	body := `{"files":[` + rows + `],"total":3}`
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user", "**/api/ui/prefs", "**/api/files/url*"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"volumes":[],"prefs":{},"url":"about:blank"}`),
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
	// 打开第一张的预览（点文件名链接）。
	if err := page.Locator("#v2-file-body tr").First().Locator("a.mono").Click(
		playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("打开预览: %v", err)
	}
	if err := waitLoc(page, "#v2-preview", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("预览未打开: %v", err)
	}
	// 按 → 切到下一张 ⇒ 播报位置与文件名。
	if err := page.Keyboard().Press("ArrowRight"); err != nil {
		t.Fatalf("按 →: %v", err)
	}
	var live string
	for i := 0; i < 200; i++ {
		txt, err := page.Locator("#v2-live").TextContent()
		if err != nil {
			t.Fatalf("读播报区: %v", err)
		}
		live = txt
		if strings.Contains(txt, "个：") {
			break
		}
	}
	if !strings.Contains(live, "2 / 3") || !strings.Contains(live, "p1.png") {
		t.Fatalf("预览切换应播报「第 2 / 3 个：p1.png」，实际 %q", live)
	}
}
