// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_issues_pane_e2e_test.go —— 待处理事项分区的窄屏与忙碌态契约。
//
// 缺陷背景（2026-12-10 真实浏览器实测）：
//   · 窄屏卡片化时「路径/说明」列只有 126px 宽，外部卷那种无空格长路径折成 6 行且没有 title；
//   · 「立即扫描」只把按钮变灰，大库跑几十秒期间没有任何可见反馈（文案不变）。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_IssuesPanePathSpansAndScanShowsBusy(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(600, 900); err != nil {
		t.Fatalf("设置窄屏视口: %v", err)
	}

	longPath := "s/" + "ab" + "/blob-0-" + "x" + "xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"
	issues := `{"items":[{"id":"i1","kind":"blob_read_failed","volume":"mydisk","path":"` + longPath + `",
		"detail":"校验失败：远端与本地不一致（第 1 段）","attempts":1,"retryable":false,
		"status":"needs_human","first_seen":"2026-12-01T00:00:00Z","last_seen":"2026-12-10T00:00:00Z"}],"total":1}`
	if err := page.Route("**/api/issues?**", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(issues),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route issues: %v", err)
	}
	if err := page.Route("**/api/issues/scan", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"success":true,"reported":2}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route scan: %v", err)
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/console/issues"); err != nil {
		t.Fatalf("打开事项页: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-issues tr:not([data-loading])", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("事项行未渲染: %v", err)
	}

	// ① 窄屏：路径单元格跨整行（宽度接近卡片宽，而不是 126px 的网格格），且带 title。
	if werr := waitEval(page, `() => {
		const td = document.querySelector('#v2-cs-issues td.ipath');
		if (!td) { return false; }
		const rowW = td.closest('tr').getBoundingClientRect().width;
		const w = td.getBoundingClientRect().width;
		return w > rowW * 0.8 && (td.getAttribute('title') || '').length > 20;
	}`); werr != nil {
		m, _ := page.Evaluate(`() => {
			const td = document.querySelector('#v2-cs-issues td.ipath');
			return { cls: td ? td.className : null, w: td ? Math.round(td.getBoundingClientRect().width) : 0,
				rowW: td ? Math.round(td.closest('tr').getBoundingClientRect().width) : 0,
				title: td ? (td.getAttribute('title') || '').length : 0 };
		}`, nil)
		t.Fatalf("窄屏路径列应跨整行且带 title（实际 %v）: %v", m, werr)
	}
	// 页面不得横向溢出。
	if ov, _ := page.Evaluate(`() => document.documentElement.scrollWidth - document.documentElement.clientWidth`, nil); ov.(int) > 0 {
		t.Fatalf("窄屏横向溢出 %vpx", ov)
	}

	// ② 「立即扫描」：接口挂住期间按钮文案必须是「扫描中…」且 aria-busy=true。
	release := make(chan struct{})
	if err := page.Route("**/api/issues/scan", func(route playwright.Route) {
		<-release
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"success":true,"reported":2}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route scan(slow): %v", err)
	}
	if err := page.Locator("#v2-cs-issues-scan").Click(); err != nil {
		t.Fatalf("点扫描: %v", err)
	}
	if werr := waitEval(page, `() => {
		const b = document.getElementById('v2-cs-issues-scan');
		return b && b.textContent.trim() === '扫描中…' && b.getAttribute('aria-busy') === 'true' && b.disabled;
	}`); werr != nil {
		m, _ := page.Evaluate(`() => { const b = document.getElementById('v2-cs-issues-scan'); return { t: b.textContent.trim(), busy: b.getAttribute('aria-busy'), d: b.disabled }; }`, nil)
		t.Fatalf("扫描期间应显示「扫描中…」+ aria-busy + 禁用（实际 %v）: %v", m, werr)
	}
	close(release)
	// 结束后复位，并把结果播报给读屏（不只靠 toast）。
	if werr := waitEval(page, `() => {
		const b = document.getElementById('v2-cs-issues-scan');
		const live = document.getElementById('v2-live');
		return b.textContent.trim() === '立即扫描' && !b.disabled && !b.getAttribute('aria-busy') &&
			!!(live && (live.textContent || '').indexOf('存储审查') >= 0);
	}`); werr != nil {
		m, _ := page.Evaluate(`() => {
			const b = document.getElementById('v2-cs-issues-scan');
			return { t: b.textContent.trim(), d: b.disabled, live: (document.getElementById('v2-live') || {}).textContent };
		}`, nil)
		t.Fatalf("扫描结束应复位并播报结果（实际 %v）: %v", m, werr)
	}
}
