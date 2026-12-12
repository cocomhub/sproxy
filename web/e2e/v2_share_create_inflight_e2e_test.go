// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_share_create_inflight_e2e_test.go —— 「创建分享」必须防连点。
//
// 缺陷背景（2026-12-07，人工使用体验）：「创建分享」是**创建实体 + 真实副作用**（每次点击生成一条
// 可访问链接）。点到结果出现之间没有反馈 ⇒ 慢网络连点会建出多条分享，用户只能逐条撤销。

import (
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_ShareCreateIgnoresDoubleClick(t *testing.T) {
	t.Parallel()
	var posts int32
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	fileBody := `{"files":[{"name":"a.mp4","size":1,"is_dir":false,"mod_time":1700000000,"checksum":"c1"}],"total":1}`
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(fileBody),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	release := make(chan struct{})
	if err := page.Route("**/api/shares", func(route playwright.Route) {
		if route.Request().Method() != "POST" {
			// GET 只在**创建请求真的到达之后**才返回该条：否则列表先出现，会让
			// 「等列表出现」在 POST 落地前就通过 ⇒ `posts` 断言与请求赛跑
			// （批量并行时实测依赖 0 条，单跑却绿 —— 经典时序脆）。
			body := `{"shares":[]}`
			if atomic.LoadInt32(&posts) > 0 {
				body = `{"shares":[{"token":"tok1","filename":"a.mp4","downloads":0}]}`
			}
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(body),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
			return
		}
		atomic.AddInt32(&posts, 1)
		<-release
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"token":"tok1"}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route shares: %v", err)
	}
	for _, pat := range []string{"**/api/files/meta*", "**/api/versions*", "**/api/volumes", "**/api/volumes/user", "**/api/ui/prefs"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"meta":{},"versions":[],"shares":[],"volumes":[],"prefs":{},"extra":{},"stored":{}}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/#/files", playwright.PageGotoOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("文件行未渲染: %v", err)
	}
	if err := page.Locator("#v2-file-body tr").First().Locator("button[data-action=detail]").Click(
		playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("打开详情: %v", err)
	}
	if err := page.Locator("[data-drtab=share]").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("切到分享分区: %v", err)
	}
	btn := page.Locator("#v2-share-create")
	if err := waitLoc(page, "#v2-share-create", playwright.WaitForSelectorStateVisible, 6000); err != nil {
		t.Fatalf("创建分享按钮未出现: %v", err)
	}
	if err := btn.Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("首次点击: %v", err)
	}
	if dis, err := btn.IsDisabled(); err != nil || !dis {
		t.Fatalf("在途期间创建分享按钮应 disabled（err=%v）", err)
	}
	for i := 0; i < 2; i++ {
		_ = btn.Click(playwright.LocatorClickOptions{Timeout: e2eTimeout(), Force: playwright.Bool(true)})
	}
	close(release)
	// 链接只在列表里出现一次（`#v2-share-result` 不再重复同一 URL）。
	if err := waitLoc(page, "#v2-share-list [data-share-token=\"tok1\"]", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("创建结果未进列表: %v", err)
	}
	if n := atomic.LoadInt32(&posts); n != 1 {
		t.Fatalf("连点只应创建 1 条分享，实际 %d 条", n)
	}
}
