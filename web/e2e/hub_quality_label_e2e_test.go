// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// hub_quality_label_e2e_test.go —— Hub 节点表的**质量分档必须显示中文状态词**。
//
// 被判定的缺陷（2026-12-04）：`/api/hub/nodes` 的 `quality` 是机器值（healthy/degraded/
// stale/unknown），控制台此前把它**原样**显示在中文界面里；且后端在「无 mux（无观测面）」
// 时返回 healthy —— 「没看见任何信号」也报健康。
//
// 为什么用 route mock：构造真实 mux 节点需要起多路复用链路，与「展示口径」无关。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

const hubNodesQualityBody = `{"nodes":[
 {"id":"node-a","services":["file"],"quality":"healthy","rtt_ms":12,"virtual_ip":"10.0.0.1"},
 {"id":"node-b","services":["relay"],"quality":"unknown","rtt_ms":-1,"virtual_ip":"10.0.0.2"}]}`

// TestHubNodes_QualityIsLocalized 质量分档渲染中文（健康/未知），且不得出现英文机器值。
func TestHubNodes_QualityIsLocalized(t *testing.T) {
	// sproxy:serial: Playwright 浏览器 fixture 共享页面/路由拦截状态，串行更稳。
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	for _, rt := range []struct{ pattern, body string }{
		{"**/api/hub/nodes", hubNodesQualityBody},
		{"**/api/hub/stats", `{}`},
	} {
		body := rt.body
		if err := page.Route(rt.pattern, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", rt.pattern, err)
		}
	}

	cacheE2EOpenConsoleSection(t, page, baseURL, "hub")
	if err := waitLoc(page, "#v2-hub-body tr", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("等待 Hub 节点表: %v", err)
	}
	text, err := page.Locator("#v2-hub-body").TextContent()
	if err != nil {
		t.Fatalf("读取节点表: %v", err)
	}
	if !containsAny(text, []string{"健康"}) || !containsAny(text, []string{"未知"}) {
		t.Fatalf("质量分档应渲染中文（健康/未知）: %q", text)
	}
	for _, raw := range []string{"healthy", "unknown", "degraded", "stale"} {
		if containsAny(text, []string{raw}) {
			t.Fatalf("界面不得显示英文机器值 %q: %q", raw, text)
		}
	}
	// 无采样节点（rtt_ms=-1）应显示「未采样」，不得当 0 ms。
	if !containsAny(text, []string{"未采样"}) {
		t.Fatalf("rtt_ms=-1 应显示未采样: %q", text)
	}
}
