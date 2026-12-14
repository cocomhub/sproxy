// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_issues_filter_hash_e2e_test.go —— 事项页筛选进 URL（刷新/深链能还原）。
// 2026-12-13 实测：只有传输页进 URL，事项页刷新就丢筛选。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_IssuesFilterInURL(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	if err := page.Route("**/api/issues?**", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"items":[],"total":0}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route issues: %v", err)
	}

	// ① 深链进来 ⇒ 控件回填
	if _, err := page.Goto(baseURL + "/ui/v2/#/console/issues?q=abc&status=needs_human"); err != nil {
		t.Fatalf("打开深链: %v", err)
	}
	if err := waitEval(page, `() => {
		const q = document.getElementById('v2-cs-issues-q');
		const st = document.getElementById('v2-cs-issues-status');
		return !!q && q.value === 'abc' && !!st && st.value === 'needs_human';
	}`); err != nil {
		v, _ := page.Evaluate(`() => ({ q: (document.getElementById('v2-cs-issues-q') || {}).value, s: (document.getElementById('v2-cs-issues-status') || {}).value })`, nil)
		t.Fatalf("深链应回填控件（实际 %v）: %v", v, err)
	}
	// ② 交互后 URL 跟着变（状态 + 搜索累积）
	if _, err := page.Locator("#v2-cs-issues-status").SelectOption(playwright.SelectOptionValues{Values: &[]string{"resolved"}}); err != nil {
		t.Fatalf("切换状态: %v", err)
	}
	if err := waitEval(page, `() => location.hash.indexOf('status=resolved') >= 0 && location.hash.indexOf('q=abc') >= 0`); err != nil {
		h, _ := page.Evaluate(`() => location.hash`, nil)
		t.Fatalf("状态变化应写进 URL（实际 %v）: %v", h, err)
	}
	// ③ 刷新后仍是同一筛选（真实 reload）
	if _, err := page.Reload(); err != nil {
		t.Fatalf("刷新: %v", err)
	}
	if err := waitEval(page, `() => {
		const q = document.getElementById('v2-cs-issues-q');
		const st = document.getElementById('v2-cs-issues-status');
		return !!q && q.value === 'abc' && !!st && st.value === 'resolved';
	}`); err != nil {
		t.Fatalf("刷新后筛选应还原: %v", err)
	}
}
