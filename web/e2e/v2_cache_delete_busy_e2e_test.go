// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_cache_delete_busy_e2e_test.go —— 删池（可能逐条清空大量文件）期间，确认框保持打开且 Ok 禁用。
//
// 背景（2026-12-07，人工使用体验）：若把删除请求放在 confirmUI(...).then 里，框会先关，
// 清空期间用户毫无反馈、还能再点一次。动作必须作为 run 交回 v2confirm。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_CachePoolDeleteKeepsDialogBusy(t *testing.T) {
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	poolsBody := `{"pools":[{"name":"ui-pool","used":0,"capacity":536870912,"entries":0,"awaiting_upload":0,
	  "hits":0,"misses":0,"ui_owned":true,
	  "storages":[{"index":0,"root":"/tmp/c","used":0,"max_bytes":536870912,"available":1,"available_known":true,"unavailable":false}]}],
	  "can_manage":true}`
	if err := page.Route("**/api/cache/pools", func(route playwright.Route) {
		if route.Request().Method() == "DELETE" {
			// 挂 400ms：留出"对话框应仍打开"的观察窗口。
			_, _ = page.Evaluate(`() => new Promise(r => setTimeout(r, 400))`, nil)
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"success":true}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
			return
		}
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(poolsBody),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route pools: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"volumes":[]}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	cacheE2EOpenConsoleSection(t, page, baseURL, "cache")
	if err := waitLoc(page, "#v2-cp-body tr", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("池表未渲染: %v", err)
	}
	if err := page.Locator("#v2-cp-body tr").First().Locator("button",
		playwright.LocatorLocatorOptions{HasText: "删除"}).Click(
		playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点删除: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("确认框未出现: %v", err)
	}
	if err := page.Locator("#v2-confirm [data-act=ok]").Click(
		playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点确定: %v", err)
	}
	// 请求在途（400ms 窗口）⇒ 对话框仍可见、Ok 被禁用。
	busy := false
	for i := 0; i < 20; i++ {
		v, _ := page.Locator("#v2-confirm").IsVisible()
		d, _ := page.Locator("#v2-confirm [data-act=ok]").IsDisabled()
		if v && d {
			busy = true
			break
		}
		_, _ = page.Evaluate(`() => new Promise(r => requestAnimationFrame(() => setTimeout(r, 20)))`, nil)
	}
	if !busy {
		t.Fatal("删池请求在途时对话框应保持打开且 Ok 禁用（动作必须作为 run 交回 v2confirm）")
	}
}
