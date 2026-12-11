// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_paging_scroll_e2e_test.go —— 翻页后列表要回到顶部（真实浏览器几何断言）。
//
// 缺陷背景（2026-12-05）：任务/文件列表切到**另一页**或换了排序时内容整体替换，但滚动位置不变
// ⇒ 用户看到的还是"底部那几行"，以为按钮没生效。「加载更多」是追加，不应滚动。

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

// TestV2_TaskPagingResetsScrollToTop 锁「点下一页 ⇒ 任务表回到可视区顶部」。
func TestV2_TaskPagingResetsScrollToTop(t *testing.T) {
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	// 120 条任务：默认每页 50（tasks.pageSize）⇒ 三页，列表足够长可滚动。
	var b strings.Builder
	b.WriteString(`{"tasks":[`)
	for i := 0; i < 120; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"id":"t-%03d","url":"https://example.com/%03d","filename":"f-%03d.mp4","status":"completed","total_size":1024,"created_at":"2026-12-05T00:00:00Z"}`, i, i, i)
	}
	b.WriteString(`],"total":120}`)
	body := b.String()

	if err := page.Route("**/api/cloud/tasks?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route tasks: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user", "**/api/issues*"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"volumes":[],"items":[]}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	cacheE2EOpenConsoleSection(t, page, baseURL, "tasks")
	if err := waitLoc(page, "#v2-cs-tasks tr:not([data-loading])", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("任务行未渲染: %v", err)
	}

	// 把内容区滚到底（模拟用户看完一页后点「下一页」）。
	if _, err := page.Evaluate(`() => {
		const c = document.querySelector('.content');
		if (c) { c.scrollTop = c.scrollHeight; }
		return c ? c.scrollTop : 0;
	}`, nil); err != nil {
		t.Fatalf("滚动: %v", err)
	}
	before, _ := page.Evaluate(`() => {
		const c = document.querySelector('.content');
		return c ? c.scrollTop : 0;
	}`, nil)
	if f, ok := toFloat(before); !ok || f <= 0 {
		t.Fatalf("内容区没滚动起来（scrollTop=%v），断言无意义", before)
	}

	if err := page.Locator("#v2-cs-tasks-next").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("点下一页: %v", err)
	}
	// 等页码更新，再读滚动位置（渲染是同步的，但给一帧余量）。
	if err := waitLoc(page, "#v2-cs-tasks-page", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("页码未出现: %v", err)
	}
	after, _ := page.Evaluate(`() => {
		const c = document.querySelector('.content');
		return c ? c.scrollTop : 999999;
	}`, nil)
	// 期望：滚回**列表起始位置**（表格顶部在可视区附近），不是文档绝对 0（表格上方还有分区头）。
	if f, ok := toFloat(after); !ok || f > 260 {
		t.Fatalf("翻页后应回到列表起始位置（scrollTop 小，实测 %v）—— 用户看到的还是旧位置的空白", after)
	}
	geo, err := page.Evaluate(`() => {
		const c = document.querySelector('.content');
		const tb = document.querySelector('#v2-cs-tasks');
		const table = tb ? tb.closest('table') : null;
		if (!c || !table) { return null; }
		return { contentTop: c.getBoundingClientRect().top, tableTop: table.getBoundingClientRect().top };
	}`, nil)
	if err != nil {
		t.Fatalf("读取几何: %v", err)
	}
	if m, ok := geo.(map[string]any); ok {
		ct, _ := toFloat(m["contentTop"])
		tt, _ := toFloat(m["tableTop"])
		if tt < ct-1 || tt > ct+260 {
			t.Fatalf("翻页后表格应在内容区可视范围内：tableTop=%.1f contentTop=%.1f", tt, ct)
		}
	}
}

// toFloat 把 Evaluate 的返回值统一转成 float64（整数是 int、浮点是 float64）。
func toFloat(v any) (float64, bool) {
	s := fmt.Sprint(v)
	var f float64
	_, err := fmt.Sscanf(s, "%g", &f)
	return f, err == nil
}
