// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_tasks_select_all_e2e_test.go —— 任务表全选与 Ctrl+A 的路由。
//
// 缺陷背景（2026-12-10 真实浏览器实测，传输页）：
//   · 任务表**没有全选**（`#v2-cs-tasks-sel` 只是一个空 span）；
//   · `Ctrl+A` 去点了**文件表**的隐藏复选框 `#v2-select-all` 并播报「已全选」——
//     用户以为选中了任务，实际一个都没选；批量重试/取消一直是灰的；
//   · 全选后批量按钮也不刷新（渲染只重画表格）。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_TasksSelectAllAndCtrlATargetsTasks(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	// 两种状态各一条：failed（可重试）+ pending（可取消）。
	tasks := `{"tasks":[
		{"id":"t1","filename":"a.mp4","status":"failed","total_size":1024,"volume":"default",
		 "created_at":"2026-12-10T05:00:00Z","updated_at":"2026-12-10T05:10:00Z"},
		{"id":"t2","filename":"b.mp4","status":"pending","total_size":0,"volume":"default",
		 "created_at":"2026-12-10T05:00:00Z","updated_at":"2026-12-10T05:10:00Z"}
	],"total":2,"volume_counts":{}}`
	if err := page.Route("**/api/cloud/tasks**", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(tasks),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route tasks: %v", err)
	}
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"files":[{"name":"f.txt","size":1,"is_dir":false,"mod_time":1700000000,"checksum":"c1","volume":"default"}],"total":1}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	if _, err := page.Goto(baseURL + "/ui/v2/#/transfer"); err != nil {
		t.Fatalf("打开传输页: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-tasks tr:not([data-loading])", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("任务行未渲染: %v", err)
	}

	// ① 表头全选存在，且 aria-label 说明范围。
	if werr := waitEval(page, `() => {
		const all = document.getElementById('v2-cs-tasks-all');
		if (!all) { return false; }
		const label = all.getAttribute('aria-label') || '';
		return label.indexOf('全选当前页任务') === 0 && label.indexOf('2') >= 0;
	}`); werr != nil {
		got, _ := page.Evaluate(`() => { const a = document.getElementById('v2-cs-tasks-all'); return a ? a.getAttribute('aria-label') : null; }`, nil)
		t.Fatalf("任务表缺全选或说明范围（aria-label=%v）: %v", got, werr)
	}

	// ② 全选 ⇒ 行全勾 + 批量按钮可用（渲染后必须重算可用性）。
	if err := page.Locator("#v2-cs-tasks-all").Click(); err != nil {
		t.Fatalf("点全选: %v", err)
	}
	if werr := waitEval(page, `() => {
		const rows = [...document.querySelectorAll('#v2-cs-tasks .cb')];
		const retry = document.getElementById('v2-cs-tasks-retry');
		const cancel = document.getElementById('v2-cs-tasks-cancel');
		return rows.length === 2 && rows.every((c) => c.checked) &&
			!!retry && !retry.disabled && !!cancel && !cancel.disabled;
	}`); werr != nil {
		m, _ := page.Evaluate(`() => {
			const rows = [...document.querySelectorAll('#v2-cs-tasks .cb')];
			return { checked: rows.filter((c) => c.checked).length, total: rows.length,
				retry: document.getElementById('v2-cs-tasks-retry').disabled,
				cancel: document.getElementById('v2-cs-tasks-cancel').disabled };
		}`, nil)
		t.Fatalf("全选后应全部勾选且批量按钮可用（实际 %v）: %v", m, werr)
	}

	// ③ 取消一个行 ⇒ 表头变 indeterminate。
	if err := page.Locator("#v2-cs-tasks .cb").First().Click(); err != nil {
		t.Fatalf("取消单行: %v", err)
	}
	if werr := waitEval(page, `() => {
		const all = document.getElementById('v2-cs-tasks-all');
		return all.indeterminate === true && all.checked === false;
	}`); werr != nil {
		t.Fatalf("部分选中时表头应为 indeterminate: %v", werr)
	}

	// ④ Ctrl+A 在传输页必须选**任务**，不能去勾隐藏的文件表。
	if _, err := page.Evaluate(`() => { const f = document.getElementById('v2-select-all'); if (f) { f.checked = false; } }`, nil); err != nil {
		t.Fatalf("清空文件表全选: %v", err)
	}
	if err := page.Keyboard().Press("Control+a"); err != nil {
		t.Fatalf("按 Ctrl+A: %v", err)
	}
	if werr := waitEval(page, `() => {
		const rows = [...document.querySelectorAll('#v2-cs-tasks .cb')];
		const files = document.getElementById('v2-select-all');
		return rows.every((c) => c.checked) && !(files && files.checked);
	}`); werr != nil {
		m, _ := page.Evaluate(`() => ({
			tasks: [...document.querySelectorAll('#v2-cs-tasks .cb')].filter((c) => c.checked).length,
			files: (document.getElementById('v2-select-all') || {}).checked,
		})`, nil)
		t.Fatalf("Ctrl+A 应选任务而不是隐藏的文件表（实际 %v）: %v", m, werr)
	}
}
