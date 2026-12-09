// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_keyboard_rows_e2e_test.go —— 焦点在行内复选框时，行导航键（j / k / x）仍必须工作。
//
// 缺陷背景（2026-12-07，人工使用体验 / 键盘）：`isTyping()` 把**任何** `<input>` 都当"正在输入" ⇒
// 键盘用户 Tab 到某行的勾选框后 `j/k/x` 全部失效（只能再 Tab 出去），且 `j` 的起点是「上次 j/k 的位置」
// 而不是「自己当前所在行」。

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_RowShortcutsWorkFromCheckboxFocus(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	rows := ""
	for i := 0; i < 4; i++ {
		if i > 0 {
			rows += ","
		}
		rows += fmt.Sprintf(`{"name":"r%d.txt","size":1,"is_dir":false,"mod_time":1700000000000000000,"checksum":"c%d"}`, i, i)
	}
	body := `{"files":[` + rows + `],"total":4}`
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
	// 把焦点放到第 2 行的勾选框（模拟键盘 Tab 到那里）。
	if err := page.Locator("#v2-file-body tr").Nth(1).Locator("input.cb").Focus(); err != nil {
		t.Fatalf("聚焦第 2 行复选框: %v", err)
	}
	// ① 按 j ⇒ 应从**当前所在行**（第 2 行）往下，落到第 3 行，并播报。
	if err := page.Keyboard().Press("j"); err != nil {
		t.Fatalf("按 j: %v", err)
	}
	live, err := page.Locator("#v2-live").TextContent()
	if err != nil {
		t.Fatalf("读播报: %v", err)
	}
	if !strings.Contains(live, "第 3 行") || !strings.Contains(live, "r2.txt") {
		t.Fatalf("焦点在第 2 行时按 j 应到第 3 行（r2.txt），实际 %q", live)
	}
	// ② 行内复选框上按 x ⇒ 勾选**焦点所在行**（第 3 行），不是旧的 row-focus 行。
	if err := page.Locator("#v2-file-body tr").Nth(2).Locator("input.cb").Focus(); err != nil {
		t.Fatalf("聚焦第 3 行复选框: %v", err)
	}
	if xerr := page.Keyboard().Press("x"); xerr != nil {
		t.Fatalf("按 x: %v", xerr)
	}
	checked, cerr := page.Locator("#v2-file-body tr").Nth(2).Locator("input.cb").IsChecked()
	if cerr != nil {
		t.Fatalf("读勾选状态: %v", cerr)
	}
	if !checked {
		t.Fatalf("在复选框上按 x 应切换该行勾选")
	}
}
