// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_cache_delete_confirm_e2e_test.go —— 缓存池分区的破坏性确认必须走 v2confirm（不是原生 confirm）。
//
// 背景（2026-12-07，人工使用体验）：`cache-pools.js` 是 v1 根级脚本，但被 v2 的「缓存池」分区加载；
// 它此前用 `window.confirm` —— 同步阻塞、无 danger 样式、无焦点陷阱，与 v2 模态规范不一致。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_CachePoolDeleteUsesV2Confirm(t *testing.T) {
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	poolsBody := `{"pools":[{"name":"ui-pool","used":0,"capacity":536870912,"entries":0,"awaiting_upload":0,
	  "hits":0,"misses":0,"ui_owned":true,
	  "storages":[{"index":0,"root":"/tmp/c","used":0,"max_bytes":536870912,"available":1,"available_known":true,"unavailable":false}]}],
	  "can_manage":true}`
	if err := page.Route("**/api/cache/pools", func(route playwright.Route) {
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
	// 监听原生对话框：出现即失败（v2 必须用自绘模态）。
	nativeFired := false
	page.On("dialog", func(d playwright.Dialog) {
		nativeFired = true
		_ = d.Dismiss()
	})
	del := page.Locator("#v2-cp-body tr").First().Locator("button", playwright.LocatorLocatorOptions{HasText: "删除"})
	if err := del.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点删除: %v", err)
	}
	// v2confirm 模态必须出现，且带 danger 样式。
	if err := waitLoc(page, "#v2-confirm", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("应弹出 v2confirm 模态（未出现）: %v", err)
	}
	if nativeFired {
		t.Fatal("不得使用原生 confirm（v2 页面统一走 v2confirm）")
	}
	okBtn := page.Locator("#v2-confirm [data-act=ok]")
	if err := okBtn.WaitFor(playwright.LocatorWaitForOptions{State: playwright.WaitForSelectorStateVisible}); err != nil {
		t.Fatalf("确定按钮未出现: %v", err)
	}
	cls, _ := okBtn.GetAttribute("class")
	if !strings.Contains(cls, "btn-danger") {
		t.Fatalf("破坏性确认的确定按钮必须是 danger 样式，实际 class=%q", cls)
	}
	// 取消关闭。
	if err := page.Locator("#v2-confirm [data-act=cancel]").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("取消: %v", err)
	}
}
