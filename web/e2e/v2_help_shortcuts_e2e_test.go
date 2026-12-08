// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_help_shortcuts_e2e_test.go —— 快捷键帮助必须列出**真实实现**的全部快捷键。
//
// 缺陷背景（2026-12-07，人工使用体验 / 可发现性）：帮助面板此前是手写静态行，与实现长期漂移 ——
// Alt+1..9（分区直跳）、Alt+←/→（切换分区）、「/」（聚焦搜索）、Ctrl+A（全选）、Delete（删除所选）
// 都已实现，但帮助里一条都没有。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_HelpListsAllShortcuts(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user", "**/api/ui/prefs", "**/api/files?*"} {
		body := `{"volumes":[],"prefs":{},"files":[],"total":0}`
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/#/files", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-search", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("文件页未渲染: %v", err)
	}
	// 打开帮助（「?」快捷键）。
	if err := page.Keyboard().Press("?"); err != nil {
		t.Fatalf("按 ?: %v", err)
	}
	if err := waitLoc(page, "#v2-help", playwright.WaitForSelectorStateVisible, 6000); err != nil {
		t.Fatalf("帮助面板未打开: %v", err)
	}
	// 行必须由 JS 渲染（容器里有 kv 行），且覆盖此前缺失的 5 组键位。
	if err := waitLoc(page, "#v2-help-body .kv", playwright.WaitForSelectorStateVisible, 6000); err != nil {
		t.Fatalf("帮助行未渲染（仍是静态 HTML？）: %v", err)
	}
	text, err := page.Locator("#v2-help-body").TextContent()
	if err != nil {
		t.Fatalf("读帮助内容: %v", err)
	}
	for _, want := range []string{"Alt+1", "Alt+←", "/", "Ctrl+A", "Delete", "⌘K"} {
		if !strings.Contains(text, want) {
			t.Fatalf("帮助缺少快捷键 %q（内容：%q）", want, text)
		}
	}
}
