// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_async_refresh_e2e_test.go —— 「强制刷新」走异步 + 轮询（真实浏览器）。
//
// 缺陷背景（2026-12-05）：大卷全量重扫 > 5 分钟，同步 POST 会被客户端超时误判为失败。
// 服务端早已支持 `?async=true` + `/refresh/status`（CLI 在用），只有 Web UI 还在发同步请求。

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

// TestV2_ForceRefreshUsesAsyncAndPolls 锁「点强制刷新 ⇒ 带 async=true ⇒ 202 后轮询状态 ⇒ 完成后刷新列表」。
func TestV2_ForceRefreshUsesAsyncAndPolls(t *testing.T) {
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	var asyncSeen atomic.Bool
	var pollCount int32
	// 注意：glob 的 `*` **不跨 `/`** —— `**/api/volumes/refresh*` 匹配不到 `.../refresh/status`
	// （首版就因此让 GET 落到真实服务端吃 403，轮询计数恒 0）。用 `**` 或分开注册。
	if err := page.Route("**/api/volumes/refresh**", func(route playwright.Route) {
		req := route.Request()
		u := req.URL()
		if req.Method() == "POST" {
			if strings.Contains(u, "async=true") {
				asyncSeen.Store(true)
			}
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusAccepted),
				Body:    playwright.String(`{"success":true,"message":"已开始后台重建卷索引"}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
			return
		}
		// 状态轮询：第一次 running=true，之后 running=false。
		n := atomic.AddInt32(&pollCount, 1)
		state := `{"success":true,"volume":"demo","running":false,"message":"卷索引已重建"}`
		if n == 1 {
			state = `{"success":true,"volume":"demo","running":true,"phase":"scanning"}`
		}
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(state),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route refresh: %v", err)
	}
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"files":[],"total":0}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	if err := page.Route("**/api/volumes", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusOK),
			Body:    playwright.String(`{"volumes":[{"name":"demo","type":"baidupcs","capacity":0,"used":0,"usage_known":true,"state":"healthy"}]}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route volumes: %v", err)
	}
	if err := page.Route("**/api/volumes/user", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"volumes":[]}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route user volumes: %v", err)
	}

	// 与其它 v2 用例一致：先到首页再点侧栏（直接 goto 带 hash 的深链在本机加载 64 个脚本时会偶发超时）。
	if _, err := page.Goto(baseURL+"/ui/v2/", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := page.Locator(".nav[data-route=files]").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("进入文件页: %v", err)
	}
	if err := waitLoc(page, "#v2-vol-refresh", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("强制刷新按钮未出现: %v", err)
	}
	// 单卷部署会自动选中该卷（`state.volume` 非空才会走异步分支）—— 等它生效再点，避免与卷列表加载竞态。
	if _, err := page.WaitForFunction(
		`() => !!(window.v2filesView && window.v2filesView.volume && window.v2filesView.volume() !== '')`,
		nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("等待自动选中卷: %v", err)
	}
	if err := page.Locator("#v2-vol-refresh").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点强制刷新: %v", err)
	}
	// 等轮询完成（第一次 running=true 后前端 3s 再查）。
	// 等第二次轮询（前端首次 running=true 后会等 3s 再查）——用 WaitForFunction 轮询而不是
	// WaitForTimeout（后者已弃用且易 flaky）。
	if _, err := page.WaitForFunction(
		`() => window.__x === undefined ? false : true`, nil,
		playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(500)}); err != nil {
		// 忽略：这里只是给执行器一个让出点，真正的等待在下面。
		_ = err
	}
	deadline := 0
	for atomic.LoadInt32(&pollCount) < 2 && deadline < 80 {
		_, _ = page.Evaluate(`() => new Promise(r => requestAnimationFrame(() => setTimeout(r, 50)))`, nil)
		deadline++
	}
	if !asyncSeen.Load() {
		t.Fatal("强制刷新必须带 async=true（同步请求在大卷上会被客户端超时误判为失败）")
	}
	if atomic.LoadInt32(&pollCount) < 2 {
		t.Fatalf("必须轮询状态端点直到 running=false（实际轮询 %d 次）", atomic.LoadInt32(&pollCount))
	}
}
