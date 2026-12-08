// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_long_name_wrap_e2e_test.go —— 超长文件名/任务名必须换行，不能把表格撑宽、操作列挤到屏幕外。
//
// 缺陷背景（2026-12-07，人工使用体验）：`.table td.clip`（`overflow-wrap:anywhere`）样式早就存在，
// 但**没有任何视图用过它** ⇒ 一个 200 字符的文件名会把整张表撑得很宽，右侧「详情/下载/删除」被推出可视区。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_LongFileNameWrapsInsideCell(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	longName := strings.Repeat("very-long-name-", 18) + ".mp4"
	body := `{"files":[{"name":"` + longName + `","size":1,"is_dir":false,` +
		`"mod_time":1700000000000000000,"checksum":"c1"}],"total":1}`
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
	// ① 名称单元格内部不横向溢出（换行生效）。
	v, err := page.Evaluate(`(function(){
		var td = document.querySelector('#v2-file-body tr td.clip');
		if (!td) return 'no-clip';
		var link = td.querySelector('a');
		return (td.scrollWidth - td.clientWidth) + '|' + (link ? (link.scrollWidth - link.clientWidth) : 0);
	})()`)
	if err != nil {
		t.Fatalf("量单元格: %v", err)
	}
	got, _ := v.(string)
	if got == "no-clip" {
		t.Fatalf("名称单元格必须带 clip 类（超长名换行）")
	}
	if got != "0|0" {
		t.Fatalf("超长文件名不得横向溢出单元格（td/链接的 scrollWidth-clientWidth = %s）", got)
	}
	// ② 操作列仍在可视区内（没有被超长名字推到屏幕外）。
	box, err := page.Locator("#v2-file-body tr td.actions").First().BoundingBox()
	if err != nil || box == nil {
		t.Fatalf("读操作列位置: %v", err)
	}
	if box.X+box.Width <= 0 || box.X >= 4096 {
		t.Fatalf("操作列被挤出可视区（x=%.0f w=%.0f）", box.X, box.Width)
	}
}
