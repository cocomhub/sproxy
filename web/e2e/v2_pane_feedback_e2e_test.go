// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_pane_feedback_e2e_test.go —— 文件页/抽屉的「状态变更播报」与「保存按钮按改动启用」
// （2026-12-12 浏览器实测）。
//
// 缺陷：
//  1. 表头 Enter 排序 ⇒ 列表与 aria-sort 都变了，但没有任何播报；
//  2. 打开详情抽屉 ⇒ 无播报（焦点只是移到关闭按钮）；
//  3. 抽屉页签 ←/→ 切换 ⇒ 无播报；
//  4. Meta 编辑器恒可保存 ⇒ 对没有 extra 的文件点保存得到「extra 不能为空」。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func stubOneFile(t *testing.T, page playwright.Page) {
	t.Helper()
	routes := map[string]string{
		"**/api/files?*": `{"files":[{"name":"a.txt","size":10,"checksum":"c1","mod_time":"2026-12-01T00:00:00Z","is_dir":false}],
			"total":1,"subdir":"","volume":"main"}`,
		"**/api/files/meta?*": `{"extra":{}}`,
		"**/api/volumes":      `{"volumes":[{"name":"main","type":"local","ok":true}],"total":1}`,
		"**/api/volumes/user": `{"volumes":[{"name":"main","type":"local","ok":true}]}`,
		"**/api/ui/prefs":     `{"prefs":{}}`,
		"**/api/config":       `{"log_level":"info","log_format":"","max_upload_bytes":1073741824}`,
	}
	for pat, body := range routes {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}
}

func TestV2_SortHeaderAnnounces(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	stubOneFile(t, page)

	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("打开文件页: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name]", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("文件表未渲染: %v", err)
	}
	if err := page.Locator("th[data-sort=size]").Focus(); err != nil {
		t.Fatalf("聚焦大小表头: %v", err)
	}
	if err := page.Keyboard().Press("Enter"); err != nil {
		t.Fatalf("按 Enter 排序: %v", err)
	}
	if werr := waitEval(page, `() => {
		const live = document.getElementById('v2-live');
		const txt = live ? (live.textContent || '') : '';
		const th = document.querySelector('th[data-sort=size]');
		return txt.indexOf('已按') === 0 && !!th && th.getAttribute('aria-sort') !== 'none';
	}`); werr != nil {
		m, _ := page.Evaluate(`() => ({ live: (document.getElementById('v2-live') || {}).textContent,
			sort: (document.querySelector('th[data-sort=size]') || {}).getAttribute && document.querySelector('th[data-sort=size]').getAttribute('aria-sort') })`, nil)
		t.Fatalf("按 Enter 排序必须播报（实际 %v）: %v", m, werr)
	}
}

func TestV2_DrawerOpenAndTabSwitchAnnounce(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	stubOneFile(t, page)

	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("打开文件页: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name]", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("文件表未渲染: %v", err)
	}
	// 详情按钮（行内第一个按钮）。
	if err := page.Locator("#v2-file-body tr[data-name] button").First().Click(); err != nil {
		t.Fatalf("点详情: %v", err)
	}
	if werr := waitEval(page, `() => {
		const d = document.getElementById('v2-drawer');
		const live = document.getElementById('v2-live');
		return !!d && d.classList.contains('show') && (live.textContent || '').indexOf('文件详情已打开') >= 0;
	}`); werr != nil {
		m, _ := page.Evaluate(`() => ({ show: document.getElementById('v2-drawer').classList.contains('show'),
			live: (document.getElementById('v2-live') || {}).textContent })`, nil)
		t.Fatalf("打开抽屉必须播报「文件详情已打开：<名>」（实际 %v）: %v", m, werr)
	}
	// 页签 ←/→：焦点移到页签后按 ArrowRight 必须切换且播报。
	if err := page.Locator("#v2-drtab-info").Focus(); err != nil {
		t.Fatalf("聚焦概览页签: %v", err)
	}
	if _, err := page.Evaluate(`() => { const l = document.getElementById('v2-live'); if (l) { l.textContent = ''; } return true; }`, nil); err != nil {
		t.Fatalf("清空 live: %v", err)
	}
	if err := page.Keyboard().Press("ArrowRight"); err != nil {
		t.Fatalf("按 ArrowRight: %v", err)
	}
	if werr := waitEval(page, `() => {
		const live = document.getElementById('v2-live');
		const meta = document.getElementById('v2-drtab-meta');
		return (live.textContent || '').indexOf('已切换到') >= 0 && !!meta && meta.getAttribute('aria-selected') === 'true';
	}`); werr != nil {
		m, _ := page.Evaluate(`() => ({ live: (document.getElementById('v2-live') || {}).textContent,
			meta: (document.getElementById('v2-drtab-meta') || {}).getAttribute && document.getElementById('v2-drtab-meta').getAttribute('aria-selected') })`, nil)
		t.Fatalf("页签切换必须播报（实际 %v）: %v", m, werr)
	}
}

func TestV2_MetaSaveDisabledUntilEdited(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	stubOneFile(t, page)

	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("打开文件页: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name]", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("文件表未渲染: %v", err)
	}
	if err := page.Locator("#v2-file-body tr[data-name] button").First().Click(); err != nil {
		t.Fatalf("点详情: %v", err)
	}
	if err := waitLoc(page, "#v2-drtab-meta", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("抽屉未打开: %v", err)
	}
	// 切到 Meta 页签（点击是真实用户路径，避免依赖页签箭头）。
	if err := page.Locator("#v2-drtab-meta").Click(); err != nil {
		t.Fatalf("切 Meta 页签: %v", err)
	}
	if werr := waitEval(page, `() => {
		const save = document.getElementById('v2-meta-save');
		return !!save && save.disabled && (save.getAttribute('title') || '').indexOf('没有需要保存的修改') >= 0;
	}`); werr != nil {
		m, _ := page.Evaluate(`() => { const s = document.getElementById('v2-meta-save'); return { disabled: s.disabled, title: s.getAttribute('title') }; }`, nil)
		t.Fatalf("未改动时保存必须禁用且说明原因（实际 %v）: %v", m, werr)
	}
	// 编辑后启用；清空后仍启用（由校验报「不能为空」，而不是「没改也报」）。
	if _, err := page.Evaluate(`() => {
		const ed = document.getElementById('v2-meta-edit');
		ed.value = '{"k":1}';
		ed.dispatchEvent(new Event('input', { bubbles: true }));
		return true;
	}`, nil); err != nil {
		t.Fatalf("编辑 meta: %v", err)
	}
	if werr := waitEval(page, `() => !document.getElementById('v2-meta-save').disabled`); werr != nil {
		t.Fatalf("编辑后保存必须启用: %v", werr)
	}
}
