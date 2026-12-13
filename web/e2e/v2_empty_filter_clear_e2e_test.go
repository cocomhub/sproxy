// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_empty_filter_clear_e2e_test.go —— 「清除搜索或筛选条件可查看全部」必须配按钮，
// 点击后状态、控件、URL 三者一起复位（2026-12-13 实测：只有文案没有按钮）。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_EmptyFilterOffersClearButton(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	// 任务列表恒为空 ⇒ 任何筛选都是「无匹配」。
	for _, pat := range []string{"**/api/cloud/tasks?*", "**/api/cloud/tasks"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"tasks":[],"total":0,"page":1}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/transfer?q=zzzz&status=failed"); err != nil {
		t.Fatalf("打开带筛选的传输页: %v", err)
	}
	// ① 空态里必须有「清除筛选」按钮（此前只有一行副说明）
	if err := waitLoc(page, "#v2-cs-tasks-empty [data-empty-clear]", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("空态应提供「清除筛选」按钮: %v", err)
	}
	// ② 键盘可达（真实 Tab/聚焦）
	if err := page.Locator("#v2-cs-tasks-empty [data-empty-clear]").Focus(); err != nil {
		t.Fatalf("聚焦清除按钮: %v", err)
	}
	if v, err := page.Evaluate(`() => (document.activeElement || {}).textContent`, nil); err != nil || v != "清除筛选" {
		t.Fatalf("焦点应在清除按钮（实际 %v, err=%v）", v, err)
	}
	// ③ 点击后：状态/控件/URL 三者一起复位
	if err := page.Locator("#v2-cs-tasks-empty [data-empty-clear]").Click(); err != nil {
		t.Fatalf("点清除筛选: %v", err)
	}
	if err := waitEval(page, `() => {
		const q = document.getElementById('v2-cs-tasks-q');
		const st = document.getElementById('v2-cs-tasks-status');
		const h = String(location.hash || '');
		return !!q && q.value === '' && !!st && st.value === '' && h.indexOf('q=') < 0 && h.indexOf('status=') < 0;
	}`); err != nil {
		v, _ := page.Evaluate(`() => ({ hash: location.hash, q: (document.getElementById('v2-cs-tasks-q') || {}).value })`, nil)
		t.Fatalf("清除筛选后状态/控件/URL 应一起复位（实际 %v）: %v", v, err)
	}
}
