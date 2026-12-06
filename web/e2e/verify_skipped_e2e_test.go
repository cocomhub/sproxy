// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// verify_skipped_e2e_test.go —— 巡检「被跳过」不得渲染成「通过」（2026-12-04 审计）。
//
// 服务端 busy 时返回 `{concurrent:true, total:0, ok:0, mismatched:[]}` —— 与「真巡检完、0 个
// 核对项、全部一致」数据同形。旧渲染照常画 KPI ⇒ 用户看到「巡检通过」，而本次根本没跑。
//
// 判据（真实入口 + route mock）：KPI 网格隐藏 + 出现「已有巡检在进行中」提示。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

// TestVerify_SkippedIsNotRenderedAsPass busy 报告 ⇒ 不显示全 0 KPI，只给「已在进行中」提示。
func TestVerify_SkippedIsNotRenderedAsPass(t *testing.T) {
	// sproxy:serial: Playwright 浏览器 fixture 共享页面/路由拦截状态，串行更稳。
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	if err := page.Route("**/api/verify", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusOK),
			Body:    playwright.String(`{"total":0,"ok":0,"mismatched":[],"missing":[],"errors":[],"skipped":0,"concurrent":true}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route /api/verify: %v", err)
	}

	cacheE2EOpenConsoleSection(t, page, baseURL, "verify")
	if err := waitLoc(page, "#v2-vf-run", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("等待巡检按钮: %v", err)
	}
	if err := page.Locator("#v2-vf-run").Click(); err != nil {
		t.Fatalf("点击开始巡检: %v", err)
	}

	// 提示必须出现。
	if err := waitLoc(page, "#v2-vf-state", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("等待跳过提示: %v", err)
	}
	bannerText, err := page.Locator("#v2-vf-state").TextContent()
	if err != nil {
		t.Fatalf("读取提示: %v", err)
	}
	if !containsAny(bannerText, []string{"已有巡检在进行中"}) {
		t.Fatalf("跳过提示文案不符: %q", bannerText)
	}

	// KPI 网格必须隐藏（不得显示「核对项 0 / 一致 0」= 巡检通过）。
	if vis, verr := page.Locator("#v2-vf-kpis").IsVisible(); verr != nil {
		t.Fatalf("读取 KPI 可见性: %v", verr)
	} else if vis {
		text, _ := page.Locator("#v2-vf-kpis").TextContent()
		t.Fatalf("被跳过时不得显示 KPI（会被读成巡检通过），实际显示: %q", text)
	}
}
