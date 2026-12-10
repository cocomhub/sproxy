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
	// 用**通道**把 DELETE 挂住（不发 sleep、不靠轮询窗口）：先断言「在途 ⇒ 框仍开 + Ok 禁用」，
	// 再放行，最后断言框关闭。
	// 注意 pattern 必须是 `**/api/cache/**`：DELETE 走 `/api/cache/pools/<name>`，
	// 只写 `**/api/cache/pools` 匹配不到（glob 的 `*` 不跨 `/`），
	// 请求会落到真实服务端（401/403 立刻返回 ⇒ busy 窗口只有一帧，测试随机失败；实测本机 + master 均复现）。
	release := make(chan struct{})
	if err := page.Route("**/api/cache/**", func(route playwright.Route) {
		if route.Request().Method() == "DELETE" {
			<-release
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
		playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("点删除: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("确认框未出现: %v", err)
	}
	if err := page.Locator("#v2-confirm [data-act=ok]").Click(
		playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("点确定: %v", err)
	}
	// 请求在途（通道未放行）⇒ 对话框仍可见、Ok 被禁用。
	if werr := waitEval(page, `() => {
		const box = document.getElementById('v2-confirm');
		const ok = box && box.querySelector('[data-act=ok]');
		return !!(box && !box.hidden && ok && ok.disabled);
	}`); werr != nil {
		t.Fatal("删池请求在途时对话框应保持打开且 Ok 禁用（动作必须作为 run 交回 v2confirm）")
	}
	// 放行 ⇒ 请求完成后框关闭（回到可再次操作的状态）。
	close(release)
	if werr := waitEval(page, `() => {
		const box = document.getElementById('v2-confirm');
		return !!(box && box.hidden);
	}`); werr != nil {
		t.Fatalf("请求完成后确认框应关闭: %v", werr)
	}
}
