// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_chain_submit_inflight_e2e_test.go —— 「链式下载」提交必须防连点。
//
// 缺陷背景（2026-12-07，人工使用体验）：这是**创建实体**的动作；点「开始链式下载」到对话框关闭
// 之间没有任何反馈 ⇒ 慢网络连点会建出多个下载组（每组都真的开始下载，白占带宽与配额，要去逐个删）。

import (
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_ChainSubmitIgnoresDoubleClick(t *testing.T) {
	t.Parallel()
	var posts int32
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	release := make(chan struct{})
	if err := page.Route("**/api/cloud/groups", func(route playwright.Route) {
		if route.Request().Method() != "POST" {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"groups":[]}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
			return
		}
		atomic.AddInt32(&posts, 1)
		<-release
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"id":"g1","group_id":"g1"}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route groups: %v", err)
	}
	for _, pat := range []string{"**/api/cloud/tasks?*", "**/api/cloud/tasks", "**/api/volumes", "**/api/volumes/user", "**/api/ui/prefs", "**/api/stats", "**/api/sync/tasks", "**/api/sync/conflicts"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"items":[],"tasks":[],"volumes":[],"prefs":{},"stats":{},"total":0}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/#/transfer", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := page.Locator("#v2-chain-open").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("打开链式下载: %v", err)
	}
	if err := waitLoc(page, "#v2-chain-urls", playwright.WaitForSelectorStateVisible, 6000); err != nil {
		t.Fatalf("对话框未打开: %v", err)
	}
	if err := page.Locator("#v2-chain-urls").Fill("https://example.com/a.bin\nhttps://example.com/b.bin"); err != nil {
		t.Fatalf("填写链接: %v", err)
	}
	ok := page.Locator("#v2-chain-ok")
	if err := ok.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("首次点击: %v", err)
	}
	// 在途期间按钮必须禁用（并有「创建中…」文案）。
	if dis, err := ok.IsDisabled(); err != nil || !dis {
		t.Fatalf("在途期间提交按钮应 disabled（err=%v）", err)
	}
	for i := 0; i < 2; i++ {
		_ = ok.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(1500), Force: playwright.Bool(true)})
	}
	close(release)
	// 创建成功后对话框关闭（用 Locator.WaitFor，不碰已弃用的 Page.WaitForSelector）。
	if err := page.Locator("#v2-chain-backdrop").WaitFor(playwright.LocatorWaitForOptions{
		State: playwright.WaitForSelectorStateHidden, Timeout: playwright.Float(8000),
	}); err != nil {
		t.Fatalf("创建成功后对话框应关闭: %v", err)
	}
	if n := atomic.LoadInt32(&posts); n != 1 {
		t.Fatalf("连点只应创建 1 个下载组，实际 %d 个", n)
	}
}
