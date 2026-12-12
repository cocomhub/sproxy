// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_keys_scope_e2e_test.go —— 快捷键的**作用域**（2026-12-12 浏览器实测缺陷）。
//
// 缺陷：进回收站按 Ctrl+A ⇒ 勾中隐藏的文件表全选并播报「已全选」；按 Delete ⇒ 弹出
// 「删除所选？」却删的是**文件页里选中的文件**。事项页同样受 Ctrl+A 影响。
// 修法：`keyboard.js` 的 `listSpec()` 按路由声明「行集合 / 全选目标 / 批量删除目标」，
// 没有该能力的页不做；另加：无复选框的表按 `x` 必须播报（不得静默）、
// 命令面板的 option 行不进 Tab 序列、`/` 优先聚焦本页搜索框。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

// stubTrashAndFiles 给回收站/文件表各一行数据（文件表用来验证「隐藏表未被误勾选」）。
func stubTrashAndFiles(t *testing.T, page playwright.Page) {
	t.Helper()
	routes := map[string]string{
		"**/api/trash": `{"entries":[{"name":"gone.txt","rel":"gone.txt","volume":"main"}],"total":1}`,
		"**/api/files?*": `{"files":[{"name":"keep.txt","size":10,"checksum":"abc","mod_time":"2026-12-01T00:00:00Z","is_dir":false}],
			"total":1,"subdir":"","volume":"main"}`,
		"**/api/volumes":       `{"volumes":[{"name":"main","type":"local","ok":true}],"total":1}`,
		"**/api/volumes/user":  `{"volumes":[{"name":"main","type":"local","ok":true}]}`,
		"**/api/ui/prefs":      `{"prefs":{}}`,
		"**/api/config":        `{"log_level":"info","log_format":"","max_upload_bytes":1073741824}`,
		"**/api/cloud/tasks?*": `{"tasks":[],"total":0}`,
		"**/api/issues?**":     `{"issues":[],"total":0}`,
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

func TestV2_TrashKeysDoNotTouchHiddenFileTable(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	stubTrashAndFiles(t, page)

	if _, err := page.Goto(baseURL + "/ui/v2/#/trash"); err != nil {
		t.Fatalf("打开回收站: %v", err)
	}
	if err := waitLoc(page, "#v2-trash-body tr[data-name]", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("回收站未渲染: %v", err)
	}

	// ① Ctrl+A 不得勾中隐藏的文件表。
	if _, err := page.Evaluate(`() => {
		const all = document.getElementById('v2-select-all');
		if (all) { all.checked = false; }
		document.dispatchEvent(new KeyboardEvent('keydown', { key: 'a', ctrlKey: true, bubbles: true }));
		return true;
	}`, nil); err != nil {
		t.Fatalf("按 Ctrl+A: %v", err)
	}
	if werr := waitEval(page, `() => {
		const all = document.getElementById('v2-select-all');
		return !all || !all.checked;
	}`); werr != nil {
		t.Fatalf("回收站 Ctrl+A 勾中了隐藏的文件表（应不生效）: %v", werr)
	}

	// ② Delete 不得弹出「删除所选」（那删的是文件页选中的文件）。
	if _, err := page.Evaluate(`() => {
		document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Delete', bubbles: true }));
		return true;
	}`, nil); err != nil {
		t.Fatalf("按 Delete: %v", err)
	}
	if werr := waitEval(page, `() => {
		const c = document.getElementById('v2-confirm');
		const visible = !!c && c.getClientRects().length > 0 && c.getAttribute('aria-hidden') !== 'true';
		return !visible;
	}`); werr != nil {
		t.Fatalf("回收站 Delete 误触发「删除所选」确认框: %v", werr)
	}
}

func TestV2_KeysGiveFeedbackWhenListHasNoSelection(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	stubTrashAndFiles(t, page)

	if _, err := page.Goto(baseURL + "/ui/v2/#/trash"); err != nil {
		t.Fatalf("打开回收站: %v", err)
	}
	if err := waitLoc(page, "#v2-trash-body tr[data-name]", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("回收站未渲染: %v", err)
	}
	// j 落行，x 必须**有反馈**（回收站没有复选框 ⇒ 此前静默无反应）。
	if err := page.Locator("#v2-trash-body").Click(); err != nil {
		t.Fatalf("点回收站表: %v", err)
	}
	if _, err := page.Evaluate(`() => {
		document.dispatchEvent(new KeyboardEvent('keydown', { key: 'j', bubbles: true }));
		document.dispatchEvent(new KeyboardEvent('keydown', { key: 'x', bubbles: true }));
		return true;
	}`, nil); err != nil {
		t.Fatalf("按 j/x: %v", err)
	}
	if werr := waitEval(page, `() => {
		const live = document.getElementById('v2-live');
		return !!live && (live.textContent || '').indexOf('不支持选择') >= 0;
	}`); werr != nil {
		m, _ := page.Evaluate(`() => (document.getElementById('v2-live') || {}).textContent`, nil)
		t.Fatalf("按 x 必须有「本页不支持选择」的反馈（实际 %v）: %v", m, werr)
	}
}

func TestV2_SlashFocusesPageLocalFilter(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	stubTrashAndFiles(t, page)

	if _, err := page.Goto(baseURL + "/ui/v2/#/transfer"); err != nil {
		t.Fatalf("打开传输页: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-tasks-q", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("任务筛选框未渲染: %v", err)
	}
	if _, err := page.Evaluate(`() => {
		document.dispatchEvent(new KeyboardEvent('keydown', { key: '/', bubbles: true }));
		return true;
	}`, nil); err != nil {
		t.Fatalf("按 /: %v", err)
	}
	// 必须聚焦本页筛选框，且**没有跳到文件页**。
	if werr := waitEval(page, `() => {
		const ae = document.activeElement;
		return ae && ae.id === 'v2-cs-tasks-q' && location.hash.indexOf('#/transfer') === 0;
	}`); werr != nil {
		m, _ := page.Evaluate(`() => ({ id: document.activeElement.id, hash: location.hash })`, nil)
		t.Fatalf("传输页按 / 应聚焦任务筛选框且不跳页（实际 %v）: %v", m, werr)
	}
}

func TestV2_PaletteOptionsNotInTabOrder(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	stubTrashAndFiles(t, page)

	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("打开文件页: %v", err)
	}
	if err := page.Locator("#v2-cmdk-open").Click(); err != nil {
		t.Fatalf("打开命令面板: %v", err)
	}
	if err := waitLoc(page, "#v2-cmdk-input", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("命令面板未打开: %v", err)
	}
	// 选项行 tabindex=-1；两次 Tab 之后焦点仍在输入框（21 条命令不再吃掉 21 次 Tab）。
	if err := page.Keyboard().Press("Tab"); err != nil {
		t.Fatalf("Tab: %v", err)
	}
	if err := page.Keyboard().Press("Tab"); err != nil {
		t.Fatalf("Tab(2): %v", err)
	}
	if werr := waitEval(page, `() => {
		const items = Array.from(document.querySelectorAll('#v2-cmdk-list .cmdk-item'));
		if (!items.length) { return false; }
		const allOut = items.every((b) => b.getAttribute('tabindex') === '-1');
		return allOut && document.activeElement.id === 'v2-cmdk-input';
	}`); werr != nil {
		m, _ := page.Evaluate(`() => ({ id: document.activeElement.id,
			ti: Array.from(document.querySelectorAll('#v2-cmdk-list .cmdk-item')).slice(0, 3).map((b) => b.getAttribute('tabindex')) })`, nil)
		t.Fatalf("命令面板选项不得进 Tab 序列（实际 %v）: %v", m, werr)
	}
}
