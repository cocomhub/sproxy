// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_files_action_focus_e2e_test.go —— 行内动作完成后焦点回到列表（不落回 body）。
//
// 缺陷背景（2026-12-07，人工使用体验）：删除/重命名后列表整体重渲染，用户原本聚焦的按钮被销毁
// ⇒ 焦点落回 `<body>`；键盘用户必须从头 Tab 一遍，连续删除尤其难受。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_FilesActionKeepsFocusInList(t *testing.T) {
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	body := `{"files":[{"name":"a.mp4","size":1,"is_dir":false,"mod_time":1700000000,"checksum":"c1"},
	{"name":"b.mp4","size":2,"is_dir":false,"mod_time":1700000000,"checksum":"c2"}],"total":2}`
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"volumes":[{"name":"demo","type":"local","state":"healthy"}]}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}
	// 重命名：请求成功即可（走 openDialog 输入框路径，focus 场景更贴近真实操作）。
	if err := page.Route("**/rename?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"success":true}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route rename: %v", err)
	}

	if _, err := page.Goto(baseURL+"/ui/v2/", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := page.Locator(".nav[data-route=files]").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("进入文件页: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("文件行未渲染: %v", err)
	}
	// 点第一行的「重命名」→ 输入新名 → 确定（走 run() 路径，触发重渲染）。
	btn := page.Locator("#v2-file-body tr").First().Locator("button[data-action=rename]")
	if err := btn.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点重命名: %v", err)
	}
	if err := waitLoc(page, "#v2-dlg-input", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("输入对话框未出现: %v", err)
	}
	if err := page.Locator("#v2-dlg-input").Fill("a2.mp4"); err != nil {
		t.Fatalf("填名: %v", err)
	}
	if err := page.Locator("[data-dlg=ok]").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("确定: %v", err)
	}
	// 重渲染完成后：焦点必须在**列表容器/表格**内，而不是 body。
	ok := false
	for i := 0; i < 40; i++ {
		raw, _ := page.Evaluate(`() => {
			const a = document.activeElement;
			if (!a || a === document.body) { return { inList: false, tag: 'BODY' }; }
			const tbl = document.querySelector('#v2-file-body');
			const inList = !!(tbl && (tbl === a || tbl.closest('table') === a || (tbl.parentNode && tbl.parentNode.contains(a)) || tbl.contains(a)));
			return { inList: inList, tag: a.tagName };
		}`, nil)
		if m, isMap := raw.(map[string]any); isMap {
			if v, _ := m["inList"].(bool); v {
				ok = true
				break
			}
		}
		_, _ = page.Evaluate(`() => new Promise(r => requestAnimationFrame(() => setTimeout(r, 50)))`, nil)
	}
	if !ok {
		t.Fatal("动作完成后焦点应回到列表区域（否则键盘用户要从头 Tab）")
	}
}
