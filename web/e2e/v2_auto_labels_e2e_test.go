// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_auto_labels_e2e_test.go —— 窄屏卡片列名**自动**从表头派生（真实浏览器里执行实现本体）。
//
// 缺陷背景（2026-12-05）：19 张 `cards-narrow` 表里只有 3 张手写了 `data-label`，其余在 ≤760px
// 变成卡片后是一串裸值。改为按表头自动补（一处覆盖全部）。
//
// 为什么不在页面里找某张真实表：不同分区依赖不同接口/鉴权，断言会被夹具牵着走；
// 这里直接构造一张 `cards-narrow` 表并调用 `v2dom.syncTableLabels`，**测的是自动机制本身**
// （MutationObserver 路径也一并覆盖）。

import (
	"fmt"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

// TestV2_AutoTableLabelsSyncsHeaderIntoRows 锁「表头 → 行内 data-label」的自动派生 + 显式值优先。
func TestV2_AutoTableLabelsSyncsHeaderIntoRows(t *testing.T) {
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if _, err := page.Goto(baseURL+"/ui/v2/", playwright.PageGotoOptions{Timeout: playwright.Float(10000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, ".nav[data-route]", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("v2 未初始化: %v", err)
	}

	raw, err := page.Evaluate(`async () => {
		const dom = window.v2dom;
		if (!dom || !dom.syncTableLabels || !dom.autoLabelTables) { return { missing: true }; }
		const t = document.createElement('table');
		t.className = 'table cards-narrow';
		t.innerHTML = '<thead><tr><th><input type="checkbox"></th><th>名称</th><th>大小</th></tr></thead>' +
			'<tbody><tr><td><input type="checkbox"></td><td id="c1">a</td><td id="c2">1</td></tr></tbody>';
		document.body.appendChild(t);
		dom.syncTableLabels(t);
		const c1 = document.getElementById('c1').getAttribute('data-label');
		const c2 = document.getElementById('c2').getAttribute('data-label');
		const cb = t.querySelector('tbody td').getAttribute('data-label');   // 勾选框列（空表头）
		// 显式 label 不被覆盖。
		const t2 = document.createElement('table');
		t2.className = 'table cards-narrow';
		t2.innerHTML = '<thead><tr><th>修改时间</th></tr></thead><tbody><tr><td data-label="修改">x</td></tr></tbody>';
		document.body.appendChild(t2);
		dom.syncTableLabels(t2);
		const explicit = t2.querySelector('td').getAttribute('data-label');
		// 自动路径：附加一行后由 MutationObserver 补齐（等两个宏任务）。
		const started = dom.autoLabelTables();
		const t3 = document.createElement('table');
		t3.className = 'table cards-narrow';
		t3.innerHTML = '<thead><tr><th>任务</th><th>状态</th></tr></thead><tbody id="auto-body"></tbody>';
		document.body.appendChild(t3);
		await new Promise(r => setTimeout(r, 0));
		const row = document.createElement('tr');
		row.innerHTML = '<td id="a1">x</td><td id="a2">y</td>';
		document.getElementById('auto-body').appendChild(row);
		await new Promise(r => setTimeout(r, 50));
		const a1 = document.getElementById('a1').getAttribute('data-label');
		const a2 = document.getElementById('a2').getAttribute('data-label');
		started();
		return { c1, c2, cb, explicit, a1, a2 };
	}`, nil)
	if err != nil {
		t.Fatalf("执行: %v", err)
	}
	m, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("数据 = %v", raw)
	}
	if missing, _ := m["missing"].(bool); missing {
		t.Fatal("v2dom 缺少 syncTableLabels / autoLabelTables（接线丢了）")
	}
	got := func(k string) string { return fmt.Sprint(m[k]) }
	if got("c1") != "名称" || got("c2") != "大小" {
		t.Fatalf("按表头派生失败：c1=%q c2=%q", got("c1"), got("c2"))
	}
	if got("cb") != "" && got("cb") != "<nil>" {
		t.Fatalf("勾选框列（空表头）不应写 label，实为 %q", got("cb"))
	}
	if got("explicit") != "修改" {
		t.Fatalf("显式 data-label 被覆盖成 %q（应保留简写「修改」）", got("explicit"))
	}
	if got("a1") != "任务" || got("a2") != "状态" {
		t.Fatalf("MutationObserver 自动补齐失败：a1=%q a2=%q（新行在窄屏下会是裸值）", got("a1"), got("a2"))
	}
}
