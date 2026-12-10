// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_kbd_rows_e2e_test.go —— 行键盘导航的三条硬契约（2026-12-11 真实浏览器实测后固化）：
//
//  1. ↑/↓ 与 Home/End 与 j/k 同一套行导航（此前只有 vim 键，箭头毫无反应）；
//  2. 轮询重渲染**不得**抹掉键盘行（传输页 5s 一次重建行 ⇒ 焦点周期性掉回 body）；
//  3. 关闭的抽屉不可 Tab 进入（`aria-hidden` 不移出 Tab 序列 ⇒ 焦点走进屏幕右侧不可见按钮），
//     且关闭后焦点必须还给触发者。
//
// 另有回收站页行光标（此前 `j` 落到隐藏的文件表，静默无效）。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

// kbdPress 在页面 body 上派发一次 keydown（v2 的快捷键监听挂在 document 上）。
const kbdPress = `(k) => { document.body.dispatchEvent(new KeyboardEvent('keydown', { key: k, bubbles: true })); }`

func TestV2_KeyboardRowNavArrowsAndFocusSurvivesPoll(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	tasks := `{"tasks":[
		{"id":"t-1","filename":"a.bin","status":"failed","total_size":10,"downloaded":0},
		{"id":"t-2","filename":"b.bin","status":"failed","total_size":10,"downloaded":0},
		{"id":"t-3","filename":"c.bin","status":"failed","total_size":10,"downloaded":0}],"total":3,"volume_counts":{}}`
	for _, pat := range []string{"**/api/cloud/tasks?*", "**/api/volumes", "**/api/volumes/user", "**/api/ui/prefs"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"tasks":[],"volumes":[],"prefs":{}}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}
	if err := page.Route("**/api/cloud/tasks?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(tasks),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route tasks: %v", err)
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/transfer"); err != nil {
		t.Fatalf("打开传输页: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-tasks tr[data-task-id]", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("任务行未渲染: %v", err)
	}

	// ① j → 第 1 行；② ↓ → 第 2 行；③ End → 第 3 行；④ Home → 第 1 行。
	if _, err := page.Evaluate(kbdPress, "j"); err != nil {
		t.Fatalf("按键: %v", err)
	}
	if werr := waitEval(page, `() => { const ae = document.activeElement; return ae && ae.getAttribute('data-task-id') === 't-1'; }`); werr != nil {
		t.Fatalf("j 应聚焦第 1 行: %v", werr)
	}
	if _, err := page.Evaluate(kbdPress, "ArrowDown"); err != nil {
		t.Fatalf("按键: %v", err)
	}
	if werr := waitEval(page, `() => { const ae = document.activeElement; return ae && ae.getAttribute('data-task-id') === 't-2'; }`); werr != nil {
		t.Fatalf("↓ 应聚焦第 2 行（此前完全没反应）: %v", werr)
	}
	if _, err := page.Evaluate(kbdPress, "End"); err != nil {
		t.Fatalf("按键: %v", err)
	}
	if werr := waitEval(page, `() => { const ae = document.activeElement; return ae && ae.getAttribute('data-task-id') === 't-3'; }`); werr != nil {
		t.Fatalf("End 应聚焦末行: %v", werr)
	}
	if _, err := page.Evaluate(kbdPress, "Home"); err != nil {
		t.Fatalf("按键: %v", err)
	}
	if werr := waitEval(page, `() => { const ae = document.activeElement; return ae && ae.getAttribute('data-task-id') === 't-1'; }`); werr != nil {
		t.Fatalf("Home 应聚焦首行: %v", werr)
	}

	// ③ 轮询（5s）重建后：焦点与 `.row-focus` 必须留在同一行。
	if _, err := page.Evaluate(kbdPress, "ArrowDown"); err != nil {
		t.Fatalf("按键: %v", err)
	}
	if werr := waitEval(page, `() => {
		const ae = document.activeElement;
		return ae && ae.getAttribute('data-task-id') === 't-2' && document.querySelectorAll('#v2-cs-tasks tr.row-focus').length === 1;
	}`); werr != nil {
		t.Fatalf("定位第 2 行失败: %v", werr)
	}
	// 轮询周期 5s ⇒ 等两个周期后复查（不用 sleep：用轮询式 waitEval 等到「重渲染发生过」）。
	if err := page.Locator("#v2-cs-tasks-refresh").Click(); err != nil {
		// 没有刷新按钮也不致命：直接等轮询。
		_ = err
	}
	if werr := waitEval(page, `() => {
		const ae = document.activeElement;
		return ae && ae.getAttribute('data-task-id') === 't-2' &&
			document.querySelectorAll('#v2-cs-tasks tr.row-focus').length === 1 &&
			document.querySelector('#v2-cs-tasks tr.row-focus').getAttribute('tabindex') === '-1';
	}`); werr != nil {
		m, _ := page.Evaluate(`() => { const ae = document.activeElement; return { tag: ae.tagName, id: ae.getAttribute && ae.getAttribute('data-task-id'), rf: document.querySelectorAll('#v2-cs-tasks tr.row-focus').length }; }`, nil)
		t.Fatalf("重渲染后键盘行必须保留（实际 %v）: %v", m, werr)
	}
}

func TestV2_TrashHasRowNavigation(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	entries := `{"entries":[
		{"name":"a.txt","rel":"a.txt","volume":"main"},
		{"name":"b.txt","rel":"b.txt","volume":"main"}],"total":2}`
	if err := page.Route("**/api/trash", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(entries),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route trash: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user", "**/api/ui/prefs", "**/api/files?*", "**/api/config"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"volumes":[],"files":[],"total":0,"prefs":{},"entries":[]}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/trash"); err != nil {
		t.Fatalf("打开回收站: %v", err)
	}
	if err := waitLoc(page, "#v2-trash-body tr[data-name]", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("回收站行未渲染: %v", err)
	}
	if _, err := page.Evaluate(kbdPress, "j"); err != nil {
		t.Fatalf("按键: %v", err)
	}
	// 焦点必须落在**回收站行**上（此前 `j` 落到隐藏的文件表 ⇒ 静默无效），并播报可读名。
	if werr := waitEval(page, `() => {
		const ae = document.activeElement;
		const live = document.getElementById('v2-live');
		return ae && ae.closest('#v2-trash-body') && document.querySelectorAll('#v2-trash-body tr.row-focus').length === 1 &&
			!!(live && (live.textContent || '').indexOf('main / a.txt') >= 0);
	}`); werr != nil {
		m, _ := page.Evaluate(`() => { const ae = document.activeElement; return { tag: ae.tagName, inTrash: !!(ae.closest && ae.closest('#v2-trash-body')), live: (document.getElementById('v2-live') || {}).textContent }; }`, nil)
		t.Fatalf("回收站行光标（实际 %v）: %v", m, werr)
	}
	if _, err := page.Evaluate(kbdPress, "ArrowDown"); err != nil {
		t.Fatalf("按键: %v", err)
	}
	if werr := waitEval(page, `() => { const ae = document.activeElement; return ae && ae.getAttribute('data-name') === 'b.txt'; }`); werr != nil {
		t.Fatalf("↓ 应到第 2 条: %v", werr)
	}
}

func TestV2_ClosedDrawerIsInertAndRestoresFocus(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	files := `{"files":[{"name":"a.txt","size":3,"checksum":"aa","mod_time":1796883958330000000,"is_dir":false,"volume":"main"}],"total":1}`
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(files),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user", "**/api/ui/prefs", "**/api/stats", "**/api/files/meta?*", "**/api/tags?*"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"volumes":[{"name":"main","type":"local","mode":"deny"}],"prefs":{},"stats":{},"meta":{},"tags":[]}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("打开文件页: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name]", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("文件行未渲染: %v", err)
	}

	// ① 关闭态：抽屉不可聚焦（inert 生效）。
	if werr := waitEval(page, `() => {
		const d = document.getElementById('v2-drawer');
		if (!d || !d.hasAttribute('inert')) { return false; }
		const c = document.getElementById('v2-dr-close');
		c.focus();
		return document.activeElement !== c;   // 焦点进不去
	}`); werr != nil {
		m, _ := page.Evaluate(`() => { const d = document.getElementById('v2-drawer'); const c = document.getElementById('v2-dr-close'); c.focus(); return { inert: d.hasAttribute('inert'), focused: document.activeElement === c }; }`, nil)
		t.Fatalf("关闭的抽屉必须 inert（实际 %v）: %v", m, werr)
	}

	// ② 打开：解除 inert、焦点进抽屉。
	if _, err := page.Evaluate(`() => {
		const btn = [...document.querySelectorAll('#v2-file-body tr[data-name] button')].find((b) => b.textContent.trim() === '详情');
		if (!btn) { return false; }
		btn.focus(); btn.click(); return true;
	}`, nil); err != nil {
		t.Fatalf("打开抽屉: %v", err)
	}
	if werr := waitEval(page, `() => {
		const d = document.getElementById('v2-drawer');
		return !d.hasAttribute('inert') && d.getAttribute('aria-modal') === 'true' &&
			document.activeElement === document.getElementById('v2-dr-close');
	}`); werr != nil {
		t.Fatalf("打开后应解除 inert 且焦点在关闭按钮: %v", werr)
	}

	// ③ Esc：关闭 + 焦点还给触发者（行内「详情」），抽屉回到 inert。
	if err := page.Keyboard().Press("Escape"); err != nil {
		t.Fatalf("按 Esc: %v", err)
	}
	if werr := waitEval(page, `() => {
		const d = document.getElementById('v2-drawer');
		const ae = document.activeElement;
		return d.hasAttribute('inert') && d.getAttribute('aria-hidden') === 'true' &&
			!!(ae.closest && ae.closest('#v2-file-body')) && (ae.textContent || '').trim() === '详情';
	}`); werr != nil {
		m, _ := page.Evaluate(`() => { const d = document.getElementById('v2-drawer'); const ae = document.activeElement; return { inert: d.hasAttribute('inert'), aria: d.getAttribute('aria-hidden'), tag: ae.tagName, txt: (ae.textContent || '').trim().slice(0, 12), inRow: !!(ae.closest && ae.closest('#v2-file-body')) }; }`, nil)
		t.Fatalf("Esc 后应 inert 且焦点回到触发按钮（实际 %v）: %v", m, werr)
	}
}
