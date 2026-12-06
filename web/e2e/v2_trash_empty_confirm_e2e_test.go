// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_trash_empty_confirm_e2e_test.go —— 清空回收站期间对话框保持打开（真实浏览器）。
//
// 缺陷背景（2026-12-05）：`emptyAll` 的 onOk 不返回 Promise ⇒ 框立刻关；清空全卷回收站可能删除
// 大量文件，期间用户看不到任何进展、还会重复点。

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

// TestV2_TrashEmptyKeepsDialogOpenUntilDone 锁「清空请求未完成时对话框仍可见并可观察」。
func TestV2_TrashEmptyKeepsDialogOpenUntilDone(t *testing.T) {
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	if err := page.Route("**/api/trash**", func(route playwright.Route) {
		if route.Request().Method() == "POST" {
			// 挂 300ms：留出"对话框应当仍打开"的观察窗口。
			_, _ = page.Evaluate(`() => new Promise(r => setTimeout(r, 300))`, nil)
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"removed":3}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
			return
		}
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusOK),
			Body:    playwright.String(`{"entries":[{"name":"a.mp4","rel":"a.mp4","volume":"demo"}],"total":1}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route trash: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"volumes":[{"name":"demo","type":"local","state":"healthy"}]}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := page.Locator(".nav[data-route=trash]").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("进入回收站: %v", err)
	}
	if err := waitLoc(page, "#v2-trash-empty", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("清空按钮未出现: %v", err)
	}
	if err := page.Locator("#v2-trash-empty").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点清空: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("确认框未出现: %v", err)
	}
	if err := page.Locator("#v2-confirm [data-act=ok]").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点确定: %v", err)
	}
	// 请求在途（300ms 窗口内）⇒ 对话框必须仍可见，且 Ok 处于禁用（防重复提交）。
	var visible, disabled int32
	deadline := 0
	for deadline < 30 {
		v, _ := page.Locator("#v2-confirm").IsVisible()
		d, _ := page.Locator("#v2-confirm [data-act=ok]").IsDisabled()
		if v {
			atomic.StoreInt32(&visible, 1)
		}
		if d {
			atomic.StoreInt32(&disabled, 1)
		}
		if atomic.LoadInt32(&visible) == 1 && atomic.LoadInt32(&disabled) == 1 {
			break
		}
		_, _ = page.Evaluate(`() => new Promise(r => requestAnimationFrame(() => setTimeout(r, 20)))`, nil)
		deadline++
	}
	if atomic.LoadInt32(&visible) == 0 {
		t.Fatal("清空请求在途时对话框不应关闭（onOk 必须返回 Promise）")
	}
	if atomic.LoadInt32(&disabled) == 0 {
		t.Fatal("请求在途时 Ok 必须禁用（防重复提交）")
	}
	// 完成后框应关闭（最终一致性）。
	if err := waitLoc(page, "#v2-confirm", playwright.WaitForSelectorStateHidden, 8000); err != nil &&
		!strings.Contains(err.Error(), "hidden") {
		t.Fatalf("完成后对话框应关闭: %v", err)
	}
}
