// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_load_more_focus_e2e_test.go —— 「加载更多」后焦点落在新加载的第一行（2026-12-13 实测）。
//
// 缺陷：243 项列表点「加载更多」后按钮随「没有更多」隐藏，焦点掉到 <body>。

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_LoadMoreKeepsFocusOnNewRows(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	// 250 项：第一页 200（offset=0），第二页 50（offset=200）。
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		url := route.Request().URL()
		second := strings.Contains(url, "offset=200")
		var b strings.Builder
		b.WriteString(`{"files":[`)
		start, n := 0, 200
		if second {
			start, n = 200, 50
		}
		for i := 0; i < n; i++ {
			if i > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, `{"name":"f%03d.txt","size":1,"checksum":"c%d","mod_time":"2026-12-01T00:00:00Z","is_dir":false}`, start+i, start+i)
		}
		b.WriteString(`],"total":250,"subdir":"","volume":"default"}`)
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(b.String()),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	if err := page.Route("**/api/volumes", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusOK),
			Body:    playwright.String(`{"volumes":[{"name":"default","type":"local","ok":true}],"total":1}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route volumes: %v", err)
	}
	if err := page.AddInitScript(playwright.Script{Content: playwright.String(`() => {
		try { localStorage.setItem('sproxy_v2_volume', 'default'); } catch (e) {}
	}`)}); err != nil {
		t.Fatalf("AddInitScript: %v", err)
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("打开文件页: %v", err)
	}
	if err := waitLoc(page, "#v2-load-more", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("加载更多按钮未出现: %v", err)
	}
	// 聚焦按钮并 Enter（真实键盘路径）。
	if err := page.Locator("#v2-load-more").Focus(); err != nil {
		t.Fatalf("聚焦加载更多: %v", err)
	}
	if err := page.Keyboard().Press("Enter"); err != nil {
		t.Fatalf("按 Enter: %v", err)
	}
	// 等追加完成（250 行）且焦点在新第一行（f200.txt）。
	if werr := waitEval(page, `() => {
		if (document.querySelectorAll('#v2-file-body tr[data-name]').length < 250) { return false; }
		const ae = document.activeElement;
		const row = ae && ae.closest ? ae.closest('tr[data-name]') : null;
		return !!row && row.getAttribute('data-name') === 'f200.txt';
	}`); werr != nil {
		m, _ := page.Evaluate(`() => { const ae = document.activeElement;
			const row = ae && ae.closest ? ae.closest('tr[data-name]') : null;
			return { rows: document.querySelectorAll('#v2-file-body tr[data-name]').length,
				tag: ae && ae.tagName, row: row ? row.getAttribute('data-name') : null }; }`, nil)
		t.Fatalf("加载更多后焦点应在新加载的第一行 f200.txt（实际 %v）: %v", m, werr)
	}
}
