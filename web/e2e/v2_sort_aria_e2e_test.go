// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_sort_aria_e2e_test.go —— 可排序表头的 aria-label 必须**动态**描述「按下会怎样」。
//
// 缺陷背景（2026-12-07，人工使用体验 / 无障碍）：HTML 里写死「按名称排序」⇒ 已按名称降序时读屏仍说
// 「按名称排序」，用户不知道再按一次会发生什么（`aria-sort` 虽在，但静态 aria-label 覆盖内文，箭头不会被朗读）。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_SortHeaderAriaLabelIsDynamic(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	body := `{"files":[{"name":"a.mp4","size":2,"is_dir":false,"mod_time":1700000000000000000,"checksum":"c1"}],"total":1}`
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user", "**/api/ui/prefs"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"volumes":[],"prefs":{}}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/#/files", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "th.sortable[data-sort=size]", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("可排序表头未渲染: %v", err)
	}
	th := page.Locator("th.sortable[data-sort=size]")
	// ① 未激活 ⇒ 描述「按下升序」。
	lbl0, err := th.GetAttribute("aria-label")
	if err != nil {
		t.Fatalf("读 aria-label: %v", err)
	}
	if !strings.Contains(lbl0, "升序") || strings.Contains(lbl0, "当前") {
		t.Fatalf("未激活时应描述「按大小升序排序」，实际 %q", lbl0)
	}
	// ② 点一次 ⇒ 激活升序；aria-sort=ascending，label 说明「当前升序，按下改为降序」。
	if err := th.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点排序表头: %v", err)
	}
	if err := waitLoc(page, "th.sortable[data-sort=size][aria-sort=ascending]", playwright.WaitForSelectorStateVisible, 6000); err != nil {
		t.Fatalf("排序后 aria-sort 异常: %v", err)
	}
	lbl1, _ := th.GetAttribute("aria-label")
	if !strings.Contains(lbl1, "当前升序") || !strings.Contains(lbl1, "降序") {
		t.Fatalf("升序激活后 label 应说明「当前升序，按下改为降序」，实际 %q", lbl1)
	}
	// ③ 再点一次 ⇒ 降序。
	if err := th.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("再点排序表头: %v", err)
	}
	if err := waitLoc(page, "th.sortable[data-sort=size][aria-sort=descending]", playwright.WaitForSelectorStateVisible, 6000); err != nil {
		t.Fatalf("降序后 aria-sort 异常: %v", err)
	}
	lbl2, _ := th.GetAttribute("aria-label")
	if !strings.Contains(lbl2, "当前降序") || !strings.Contains(lbl2, "升序") {
		t.Fatalf("降序激活后 label 应说明「当前降序，按下改为升序」，实际 %q", lbl2)
	}
}
