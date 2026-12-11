// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_files_search_hash_e2e_test.go —— 文件页搜索词入 URL 的回归（2026-12-11 实测缺口）。
//
//  1. 深链 `#/files?q=<term>`：输入框回填、列表按词过滤（刷新/复制链接不再丢搜索）；
//  2. 输入 + Enter：hash 带上 `?q=`；点「清除」：hash 去掉 `?q=`。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_FilesSearchLivesInURL(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	// 先注册通用桩，再注册本用例的专用路由（Playwright 后注册者优先）。
	stubV2Shell(t, page)
	files := `{"files":[
		{"name":"alpha-001.txt","size":3,"checksum":"aa","mod_time":1796883958330000000,"is_dir":false,"volume":"main"},
		{"name":"beta-002.txt","size":3,"checksum":"bb","mod_time":1796883958330000000,"is_dir":false,"volume":"main"}],
		"total":2}`
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(files),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	// 搜索走 `/api/files/search?q=…`（服务端过滤）⇒ 按 q 回不同的命中集。
	search := func(route playwright.Route) {
		u := route.Request().URL()
		body := `{"files":[],"total":0}`
		if strings.Contains(u, "q=alpha") {
			body = `{"files":[{"name":"alpha-001.txt","size":3,"checksum":"aa","mod_time":1796883958330000000,"is_dir":false,"volume":"main"}],"total":1}`
		} else if strings.Contains(u, "q=beta") {
			body = `{"files":[{"name":"beta-002.txt","size":3,"checksum":"bb","mod_time":1796883958330000000,"is_dir":false,"volume":"main"}],"total":1}`
		}
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}
	if err := page.Route("**/api/files/search?*", search); err != nil {
		t.Fatalf("Route search: %v", err)
	}

	// ① 深链：hash 带 q ⇒ 输入框回填 + 列表按词过滤。
	if _, err := page.Goto(baseURL + "/ui/v2/#/files?q=alpha"); err != nil {
		t.Fatalf("打开深链: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name]", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("列表未渲染: %v", err)
	}
	if werr := waitEval(page, `() => {
		const inp = document.getElementById('v2-search');
		const names = [...document.querySelectorAll('#v2-file-body tr[data-name]')].map((r) => r.getAttribute('data-name'));
		return inp.value === 'alpha' && names.length === 1 && names[0] === 'alpha-001.txt';
	}`); werr != nil {
		m, _ := page.Evaluate(`() => {
			const inp = document.getElementById('v2-search');
			const names = [...document.querySelectorAll('#v2-file-body tr[data-name]')].map((r) => r.getAttribute('data-name'));
			return { input: inp.value, names: names };
		}`, nil)
		t.Fatalf("深链应回填搜索词并按词过滤（实际 %v）: %v", m, werr)
	}

	// ② 清除 ⇒ hash 不再带 q，列表恢复。
	if err := page.Locator("#v2-search-clear").Click(); err != nil {
		t.Fatalf("点清除: %v", err)
	}
	if werr := waitEval(page, `() => {
		const inp = document.getElementById('v2-search');
		const names = [...document.querySelectorAll('#v2-file-body tr[data-name]')].map((r) => r.getAttribute('data-name'));
		return inp.value === '' && location.hash.indexOf('?q=') < 0 && names.length === 2;
	}`); werr != nil {
		m, _ := page.Evaluate(`() => ({ hash: location.hash, input: document.getElementById('v2-search').value, n: document.querySelectorAll('#v2-file-body tr[data-name]').length })`, nil)
		t.Fatalf("清除后 hash 不应再带 q（实际 %v）: %v", m, werr)
	}

	// ③ 输入 + Enter ⇒ hash 带 q。
	if err := page.Locator("#v2-search").Fill("beta"); err != nil {
		t.Fatalf("填搜索词: %v", err)
	}
	if err := page.Locator("#v2-search").Press("Enter"); err != nil {
		t.Fatalf("按 Enter: %v", err)
	}
	if werr := waitEval(page, `() => location.hash.indexOf('q=beta') >= 0`); werr != nil {
		m, _ := page.Evaluate(`() => location.hash`, nil)
		t.Fatalf("搜索后 hash 应含 q=beta（实际 %v）: %v", m, werr)
	}
}
