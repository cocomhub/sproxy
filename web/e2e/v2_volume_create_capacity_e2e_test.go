// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_volume_create_capacity_e2e_test.go —— 建卷「容量」非法输入必须报错，不能静默变成「不限」。
//
// 缺陷背景（2026-12-07，人工使用体验）：此前 `Number(raw) || 0` —— 填 `1G` / `-5` / `12.5`
// 都会得到 **0 = 不限**（配额本意反转成无限），用户还以为限住了。

import (
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_CreateVolumeRejectsInvalidCapacity(t *testing.T) {
	t.Parallel()
	var posts int32
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user"} {
		body := `{"volumes":[]}`
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}
	if err := page.Route("**/api/volumes/user", func(route playwright.Route) {
		if route.Request().Method() == "POST" {
			atomic.AddInt32(&posts, 1)
		}
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"ok":true}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route user volumes: %v", err)
	}
	for _, pat := range []string{"**/api/ui/prefs", "**/api/stats", "**/api/secrets*"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"prefs":{},"stats":{},"secrets":[]}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/#/console/volumes", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := page.Locator("#v2-vl-create").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("打开建卷对话框: %v", err)
	}
	if err := waitLoc(page, "#v2-vc-cap", playwright.WaitForSelectorStateVisible, 6000); err != nil {
		t.Fatalf("建卷表单未显示: %v", err)
	}
	if err := page.Locator("#v2-vc-name").Fill("e2ecap"); err != nil {
		t.Fatalf("填写名称: %v", err)
	}
	// 单位写法（非字节）必须被拒。
	if err := page.Locator("#v2-vc-cap").Fill("1G"); err != nil {
		t.Fatalf("填写容量: %v", err)
	}
	if err := page.Locator("[data-vc=ok]").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点创建: %v", err)
	}
	// 对话框仍在 + 模块内给出原因 + 没有发出创建请求。
	if err := waitLoc(page, "#v2-vc-cap", playwright.WaitForSelectorStateVisible, 3000); err != nil {
		t.Fatalf("非法容量时对话框应保持打开: %v", err)
	}
	if n := atomic.LoadInt32(&posts); n != 0 {
		t.Fatalf("非法容量不得发起创建请求（实际 %d 次）", n)
	}
	// 负数同样必须被拒。
	if err := page.Locator("#v2-vc-cap").Fill("-5"); err != nil {
		t.Fatalf("填写负数: %v", err)
	}
	if err := page.Locator("[data-vc=ok]").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点创建(负数): %v", err)
	}
	if n := atomic.LoadInt32(&posts); n != 0 {
		t.Fatalf("负容量不得发起创建请求（实际 %d 次）", n)
	}
}
