// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_issues_server_paging_e2e_test.go —— 事项表**真的**使用服务端分页（limit 是必需能力）。
//
// 背景（2026-12-05）：此前 UI 写 `?limit=100` 但服务端忽略它（全量返回），前端只能用「渲染上限」
// 掩盖。现在服务端实现 offset/limit/q，前端按页请求并用 `total` 渲染「第 X / Y 页」。

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

// TestV2_IssuesServerSidePaging 锁「翻页请求带 offset、页码来自服务端 total、搜索走 q 参数」。
func TestV2_IssuesServerSidePaging(t *testing.T) {
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	const total = 130
	var offsets []string
	var sawQ string
	mk := func(off int) string {
		var b strings.Builder
		fmt.Fprintf(&b, `{"total":%d,"has_more":%v,"offset":%d,"limit":50,"stats":{},"items":[`, total, off+50 < total, off)
		n := 50
		if total-off < n {
			n = total - off
		}
		for i := 0; i < n; i++ {
			if i > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, `{"id":"iss-%03d","kind":"blob_chunk_missing","volume":"demo","path":"p/%03d.bin","status":"needs_human"}`, off+i, off+i)
		}
		b.WriteString(`]}`)
		return b.String()
	}
	if err := page.Route("**/api/issues?*", func(route playwright.Route) {
		u := route.Request().URL()
		if i := strings.Index(u, "q="); i >= 0 {
			sawQ = u[i:]
		}
		off := 0
		if i := strings.Index(u, "offset="); i >= 0 {
			fmt.Sscanf(u[i:], "offset=%d", &off)
			offsets = append(offsets, fmt.Sprint(off))
		}
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(mk(off)),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route issues: %v", err)
	}
	// 无查询串的形态（首屏）也要能响应。
	if err := page.Route("**/api/issues", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(mk(0)),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route issues(no qs): %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user", "**/api/cloud/tasks*", "**/api/stats", "**/api/audit*"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"volumes":[],"tasks":[],"items":[]}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	cacheE2EOpenConsoleSection(t, page, baseURL, "issues")
	if err := waitLoc(page, "#v2-cs-issues tr:not([data-loading])", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("事项行未渲染: %v", err)
	}
	// 首页：50 行 + 页码显示服务端 total（130 ⇒ 3 页）。
	raw, _ := page.Evaluate(`() => ({
		rows: document.querySelectorAll('#v2-cs-issues tr').length,
		page: (document.querySelector('#v2-cs-issues-page') || {}).textContent || '',
		prevDisabled: !!(document.querySelector('#v2-cs-issues-prev') || {}).disabled,
		nextDisabled: !!(document.querySelector('#v2-cs-issues-next') || {}).disabled
	})`, nil)
	m, _ := raw.(map[string]any)
	if rows, _ := toFloat(m["rows"]); rows != 50 {
		t.Fatalf("首页应渲染 50 行（页大小），实际 %v", rows)
	}
	if pg, _ := m["page"].(string); !strings.Contains(pg, "3") {
		t.Fatalf("页码应显示共 3 页（total=130 / 50），实际 %q", pg)
	}
	if d, _ := m["prevDisabled"].(bool); !d {
		t.Fatal("首页「上一页」应禁用")
	}
	if d, _ := m["nextDisabled"].(bool); d {
		t.Fatal("首页「下一页」应可用")
	}
	// 点下一页 ⇒ 请求带 offset=50。
	if err := page.Locator("#v2-cs-issues-next").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("点下一页: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-issues tr:not([data-loading])", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("第二页未渲染: %v", err)
	}
	found := false
	for _, o := range offsets {
		if o == "50" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("翻页必须带 offset=50（实际请求 %v）", offsets)
	}
	// 搜索 ⇒ 走服务端 q 参数（不是前端过滤）。
	if err := page.Locator("#v2-cs-issues-q").Fill("p/12"); err != nil {
		t.Fatalf("填搜索: %v", err)
	}
	deadline := 0
	for sawQ == "" && deadline < 40 {
		_, _ = page.Evaluate(`() => new Promise(r => requestAnimationFrame(() => setTimeout(r, 50)))`, nil)
		deadline++
	}
	if sawQ == "" {
		t.Fatal("搜索必须走服务端 q 参数（前端过滤只覆盖已取回子集 = 假筛选）")
	}
}
