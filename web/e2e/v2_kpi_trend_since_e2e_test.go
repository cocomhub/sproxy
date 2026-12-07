// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_kpi_trend_since_e2e_test.go —— 「近 1 小时失败」KPI 走服务端 since + total。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_TrendKPIUsesServerSince(t *testing.T) {
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	var sawSince bool
	if err := page.Route("**/api/cloud/tasks?*", func(route playwright.Route) {
		u := route.Request().URL()
		if strings.Contains(u, "since=") && strings.Contains(u, "status=failed") {
			sawSince = true
		}
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusOK),
			Body:    playwright.String(`{"tasks":[],"total":7,"volume_counts":{}}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route tasks: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user", "**/api/issues*", "**/api/audit*", "**/api/cloud/groups*", "**/api/sync/tasks*", "**/api/sync/conflicts*"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"volumes":[],"items":[],"tasks":[],"groups":[],"conflicts":[]}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}
	if err := page.Route("**/api/stats", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"disk_usage":{"total_files":0,"total_size":0}}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route stats: %v", err)
	}

	if _, err := page.Goto(baseURL+"/ui/v2/", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := page.Locator(".nav[data-route=console]").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("进入控制台: %v", err)
	}
	deadline := 0
	for !sawSince && deadline < 60 {
		_, _ = page.Evaluate(`() => new Promise(r => requestAnimationFrame(() => setTimeout(r, 50)))`, nil)
		deadline++
	}
	if !sawSince {
		t.Fatal("趋势 KPI 必须带 since + status=failed（服务端过滤），否则超过 200 条会少算")
	}
	// KPI 显示服务端 total（7），而不是前端数出来的 0。
	raw, _ := page.Evaluate(`() => {
		const cells = Array.from(document.querySelectorAll('#v2-cs-kpis .kpi, #v2-cs-kpis > *'));
		for (const c of cells) { if ((c.textContent || '').indexOf('近 1h 失败') !== -1) { return c.textContent; } }
		return '';
	}`, nil)
	txt, _ := raw.(string)
	if !strings.Contains(txt, "7") {
		t.Fatalf("KPI 应显示服务端 total（7），实际 %q", txt)
	}
}
