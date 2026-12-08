// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_confirm_plain_text_e2e_test.go —— 破坏性确认的文案必须是**纯文本**。
//
// 缺陷背景（2026-12-07，人工使用体验）：确认框用 `textContent` 渲染，而文案里写了 markdown 强调
// （`**覆盖**` / `**全部卷**`）⇒ 用户在对话框里看到字面的星号，像未完成的模板。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_ConfirmMessageHasNoMarkdownStars(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	// 回收站里有条目 ⇒ 可以打开「清空全部卷」的破坏性确认。
	entry := `{"name":"a.mp4","rel":"a.mp4","volume":"main"}`
	if err := page.Route("**/api/trash", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"entries":[` + entry + `],"total":1}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route trash: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user", "**/api/ui/prefs", "**/api/files?*", "**/api/config", "**/api/stats"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"volumes":[],"files":[],"total":0,"prefs":{},"stats":{}}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/#/trash", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := page.Locator("#v2-trash-empty").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("打开清空确认: %v", err)
	}
	msg := page.Locator("#v2-confirm-msg")
	if err := waitLoc(page, "#v2-confirm-msg", playwright.WaitForSelectorStateVisible, 6000); err != nil {
		t.Fatalf("确认框未出现: %v", err)
	}
	txt, err := msg.TextContent()
	if err != nil {
		t.Fatalf("读文案: %v", err)
	}
	if strings.Contains(txt, "**") {
		t.Fatalf("确认文案里出现了字面星号: %q", txt)
	}
	if !strings.Contains(txt, "全部卷") {
		t.Fatalf("确认文案应说明影响范围（全部卷），实际 %q", txt)
	}
}
