// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_write_inflight_e2e_test.go —— 设置面板的写按钮必须防连点（慢网络下"没反馈 ⇒ 连点"）。
//
// 缺陷背景（2026-12-07，人工使用体验）：四个写按钮此前**都没有**在途保护 ——
// 双击「保存隧道开关」会发出两次 `PUT /api/config`；注册按钮连点等于注册两次（服务端每次签发新凭据）。

import (
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_SettingsWriteButtonIgnoresDoubleClick(t *testing.T) {
	var puts int32
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	// release 卡住第一次 PUT 的响应：把「在途」窗口交给测试**确定性地**控制
	// （不用 time.Sleep —— sleep 棘轮直接拦，固定等待也是 flaky 来源）。
	release := make(chan struct{})
	if err := page.Route("**/api/config", func(route playwright.Route) {
		switch route.Request().Method() {
		case "PUT":
			atomic.AddInt32(&puts, 1)
			<-release
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"web_tunnel":true}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		default:
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"web_tunnel":false}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}
	}); err != nil {
		t.Fatalf("Route config: %v", err)
	}
	for _, pat := range []string{"**/api/ui/prefs", "**/api/volumes", "**/api/volumes/user", "**/api/stats", "**/api/auth/**"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"prefs":{},"volumes":[],"stats":{}}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/", playwright.PageGotoOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := page.Locator("#v2-settings-open").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("打开设置: %v", err)
	}
	if err := waitLoc(page, "#v2-set-tunnel-save", playwright.WaitForSelectorStateVisible, 6000); err != nil {
		t.Fatalf("设置面板未打开: %v", err)
	}
	// 保存按钮「有改动才启用」⇒ 先切换一次开关，否则按钮是禁用的（点不动）。
	if err := page.Locator("#v2-set-tunnel").Check(); err != nil {
		t.Fatalf("切换隧道开关: %v", err)
	}
	if werr := waitEval(page, `() => document.getElementById('v2-set-tunnel-save').disabled === false`); werr != nil {
		t.Fatalf("切换后保存按钮应启用: %v", werr)
	}
	btn := page.Locator("#v2-set-tunnel-save")
	// 第一次点击 ⇒ 请求在途，按钮必须立刻进入 busy（disabled + aria-busy）。
	if err := btn.Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("首次点击: %v", err)
	}
	if dis, err := btn.IsDisabled(); err != nil || !dis {
		t.Fatalf("在途期间按钮应 disabled（err=%v)", err)
	}
	// 在途期间的重复点击必须被忽略（disabled 吞掉 + guard 的 busy 短路）。
	for i := 0; i < 2; i++ {
		_ = btn.Click(playwright.LocatorClickOptions{Timeout: e2eTimeout(), Force: playwright.Bool(true)})
	}
	close(release)
	// 成功 toast 出现 = 第一次请求真的完成了（不用固定等待/轮询）。
	waitTextVisible(t, page, "#v2-toasts", "隧道开关已保存", 8000)
	if n := atomic.LoadInt32(&puts); n != 1 {
		t.Fatalf("连点三次只应发出 1 次 PUT /api/config，实际 %d 次", n)
	}
}
