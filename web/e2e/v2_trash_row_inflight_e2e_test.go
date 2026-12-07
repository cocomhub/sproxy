// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_trash_row_inflight_e2e_test.go —— 回收站行内按钮必须防连点。
//
// 缺陷背景（2026-12-07，人工使用体验）：点「恢复」到列表刷新之间没有任何反馈 ⇒ 慢网络下连点，
// 第二次请求必然失败（已不存在），页面弹「恢复失败」的红条 —— 但第一次其实成功了（假失败）。

import (
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_TrashRestoreIgnoresDoubleClick(t *testing.T) {
	var posts int32
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	entry := `{"name":"a.mp4","rel":"a.mp4","volume":"main"}`
	if err := page.Route("**/api/trash", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"entries":[` + entry + `],"total":1}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route trash: %v", err)
	}
	// 恢复请求：用 channel 卡住响应，「在途」窗口由测试确定性控制（不 sleep）。
	release := make(chan struct{})
	if err := page.Route("**/api/trash/restore*", func(route playwright.Route) {
		atomic.AddInt32(&posts, 1)
		<-release
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"ok":true}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route restore: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user", "**/api/ui/prefs", "**/api/files?*", "**/api/config", "**/api/stats"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"volumes":[],"files":[],"total":0,"prefs":{},"stats":{}}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/#/trash", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	btn := page.Locator("#v2-trash-body button[data-trash-restore]").First()
	if err := waitLoc(page, "#v2-trash-body button[data-trash-restore]", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("恢复按钮未渲染: %v", err)
	}
	if err := btn.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("首次点击: %v", err)
	}
	// 在途期间按钮必须禁用（否则用户看不到"正在恢复"⇒ 连点）。
	if dis, err := btn.IsDisabled(); err != nil || !dis {
		t.Fatalf("在途期间恢复按钮应 disabled（err=%v）", err)
	}
	// 连点两次（Force 跳过可操作性等待，模拟快速连点）。
	for i := 0; i < 2; i++ {
		_ = btn.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(1500), Force: playwright.Bool(true)})
	}
	close(release)
	// 成功 toast = 第一次请求真的完成（不靠固定等待）。
	waitTextVisible(t, page, "#v2-toasts", "已恢复", 8000)
	if n := atomic.LoadInt32(&posts); n != 1 {
		t.Fatalf("连点只应发出 1 次恢复请求，实际 %d 次", n)
	}
}
