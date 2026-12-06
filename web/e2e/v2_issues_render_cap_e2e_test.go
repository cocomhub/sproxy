// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_issues_render_cap_e2e_test.go —— 事项表超过渲染上限时**显式告知**（不静默截断）。
//
// 缺陷背景（2026-12-05）：`/api/issues` 不支持 limit（全量返回），而渲染层没有上限 ⇒
// 上千条事项时每次刷新重建全部 <tr>；且此前请求写着 `?limit=100` 让人误以为已截断。

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

// TestV2_IssuesOverCapShowsNotice 锁「超过上限 ⇒ 只渲染 N 行 + 提示条可见且说明被截」。
func TestV2_IssuesOverCapShowsNotice(t *testing.T) {
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	const n = 260 // > ISSUES_RENDER_CAP(200)
	var b strings.Builder
	b.WriteString(`{"items":[`)
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"id":"iss-%03d","kind":"blob_chunk_missing","volume":"demo","path":"p/%03d.bin","status":"needs_human","attempts":0}`, i, i)
	}
	b.WriteString(`],"total":` + fmt.Sprint(n) + `,"stats":{"needs_human":` + fmt.Sprint(n) + `}}`)
	issuesBody := b.String()

	if err := page.Route("**/api/issues", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(issuesBody),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route issues: %v", err)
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
	if err := waitLoc(page, "#v2-cs-issues tr", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("事项行未渲染: %v", err)
	}
	raw, err := page.Evaluate(`() => {
		const rows = document.querySelectorAll('#v2-cs-issues tr').length;
		const cap = document.querySelector('#v2-cs-issues-cap');
		return { rows: rows, capVisible: cap ? !cap.hidden : false, capText: cap ? cap.textContent : '' };
	}`, nil)
	if err != nil {
		t.Fatalf("读取: %v", err)
	}
	m, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("数据 = %v", raw)
	}
	rows, _ := toFloat(m["rows"])
	if rows != 200 {
		t.Fatalf("渲染行数应为上限 200（实际 %v）—— 超过就该截断渲染", rows)
	}
	if v, _ := m["capVisible"].(bool); !v {
		t.Fatal("超过上限时必须显示提示条（静默截断 = 假全选同族缺陷）")
	}
	txt, _ := m["capText"].(string)
	if !strings.Contains(txt, "仅显示前") {
		t.Fatalf("提示条必须说明被截断，实际 %q", txt)
	}
}
