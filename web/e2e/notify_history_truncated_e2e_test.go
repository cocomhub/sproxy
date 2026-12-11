// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// notify_history_truncated_e2e_test.go —— 通知历史「被截断」必须显式提示。
//
// 被判定的缺陷（2026-12-04）：`/api/notify/history` 静默截断（历史是有界 ring，`limit` 只取本页），
// 前端不提示 ⇒ 用户把「只给了最近 N 条」读成「这就是全部」。
//
// 为什么用 route mock：要让服务端真的攒出 >100 条历史需要驱动真实通知渠道，与判定无关。
// 这里直接给一个 `truncated: true` 的响应，断言**视图层**把它说出来。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

const notifyTruncatedBody = `{"entries":[
 {"ts":"2026-12-04T10:00:00Z","action":"upload","object":"a.bin","channel":"wecom","status":"sent","detail":"ok"}],
 "total":137,"truncated":true}`

// TestNotifyHistory_TruncatedIsSurfaced 截断时通知分区必须给出提示（且正常渲染条目）。
func TestNotifyHistory_TruncatedIsSurfaced(t *testing.T) {
	// sproxy:serial: Playwright 浏览器 fixture 共享页面/路由拦截状态，串行更稳。
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	if err := page.Route("**/api/notify/history*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(notifyTruncatedBody),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route notify/history: %v", err)
	}

	cacheE2EOpenConsoleSection(t, page, baseURL, "notify")

	// 条目照常渲染（提示不得取代数据）。
	if err := waitLoc(page, "#v2-nt-body tr:not([data-loading])", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("等待历史条目: %v", err)
	}

	// 提示必须出现在状态区（banner）且是**整句**（i18n 不做拼接）。
	loc := page.Locator("#v2-nt-state")
	if err := loc.WaitFor(playwright.LocatorWaitForOptions{
		State: playwright.WaitForSelectorStateVisible, Timeout: e2eTimeout(),
	}); err != nil {
		t.Fatalf("等待截断提示: %v", err)
	}
	text, err := loc.TextContent()
	if err != nil {
		t.Fatalf("读取提示文案: %v", err)
	}
	if !containsAny(text, []string{"仅显示最近一批通知记录"}) {
		t.Fatalf("截断提示文案不符: %q", text)
	}
}

// containsAny 判断 s 是否包含任意一个子串（e2e 断言的轻量 helper）。
func containsAny(s string, subs []string) bool {
	for _, sub := range subs {
		if len(sub) > 0 && len(s) >= len(sub) && indexOf(s, sub) >= 0 {
			return true
		}
	}
	return false
}

// indexOf 是 strings.Index 的本地替代，避免与该文件其它 import 混用（保持测试自足）。
func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
