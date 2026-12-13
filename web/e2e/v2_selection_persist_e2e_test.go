// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_selection_persist_e2e_test.go —— 文件页勾选「刷新保留、导航清空」（2026-12-13 实测）。
//
// 缺陷：勾了 2 项后点「刷新」或上传（都触发 load）⇒ 选中被静默清空
// （`renderRows` 里无条件 `state.selected = {}`）。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

const filesListBody = `{"files":[
	{"name":"a.txt","size":1,"checksum":"c1","mod_time":"2026-12-01T00:00:00Z","is_dir":false},
	{"name":"b.txt","size":2,"checksum":"c2","mod_time":"2026-12-01T00:00:00Z","is_dir":false},
	{"name":"c.txt","size":3,"checksum":"c3","mod_time":"2026-12-01T00:00:00Z","is_dir":false}],
	"total":3,"subdir":"","volume":"default"}`

func TestV2_FileSelectionSurvivesRefresh(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(filesListBody),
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
	if err := waitLoc(page, "#v2-file-body tr[data-name=\"a.txt\"] .cb", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("文件行未渲染: %v", err)
	}
	// 勾两个。
	if _, err := page.Evaluate(`() => {
		['a.txt','b.txt'].forEach((n) => { document.querySelector('#v2-file-body tr[data-name="' + n + '"] .cb').click(); });
		return true;
	}`, nil); err != nil {
		t.Fatalf("勾选: %v", err)
	}
	checked := func() any {
		v, _ := page.Evaluate(`() => Array.from(document.querySelectorAll('#v2-file-body .cb:checked'))
			.map((c) => c.closest('tr').getAttribute('data-name')).sort()`, nil)
		return v
	}
	if werr := waitEval(page, `() => document.querySelectorAll('#v2-file-body .cb:checked').length === 2`); werr != nil {
		t.Fatalf("勾选未生效: %v（实际 %v）", werr, checked())
	}
	// ① 刷新（纯数据重载）⇒ 保留。
	if _, err := page.Evaluate(`() => { document.getElementById('v2-refresh').click(); return true; }`, nil); err != nil {
		t.Fatalf("点刷新: %v", err)
	}
	if werr := waitEval(page, `() => document.querySelectorAll('#v2-file-body .cb:checked').length === 2`); werr != nil {
		t.Fatalf("刷新后勾选必须保留（实际 %v）: %v", checked(), werr)
	}
	// ② 切排序（导航）⇒ 清空。
	if _, err := page.Evaluate(`() => { document.querySelector('th[data-sort=size]').click(); return true; }`, nil); err != nil {
		t.Fatalf("切排序: %v", err)
	}
	if werr := waitEval(page, `() => document.querySelectorAll('#v2-file-body .cb:checked').length === 0`); werr != nil {
		t.Fatalf("切排序后必须清空勾选（否则批量操作作用于不可见项）: %v", werr)
	}
}

func TestV2_FileSelectionClearedOnSubdirNavigation(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(filesListBody),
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
	if err := waitLoc(page, "#v2-file-body tr[data-name=\"a.txt\"] .cb", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("文件行未渲染: %v", err)
	}
	if _, err := page.Evaluate(`() => { document.querySelector('#v2-file-body tr[data-name="a.txt"] .cb').click(); return true; }`, nil); err != nil {
		t.Fatalf("勾选: %v", err)
	}
	if werr := waitEval(page, `() => document.querySelectorAll('#v2-file-body .cb:checked').length === 1`); werr != nil {
		t.Fatalf("勾选未生效: %v", werr)
	}
	// 进入子目录 ⇒ 视图变了 ⇒ 清空。
	if _, err := page.Evaluate(`() => { location.hash = '#/files/sub'; return true; }`, nil); err != nil {
		t.Fatalf("切目录: %v", err)
	}
	if werr := waitEval(page, `() => document.querySelectorAll('#v2-file-body .cb:checked').length === 0`); werr != nil {
		t.Fatalf("切目录后必须清空勾选: %v", werr)
	}
}
