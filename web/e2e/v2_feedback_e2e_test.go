// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_feedback_e2e_test.go —— v2 反馈类体验能力的**真实浏览器**锁定。
//
// 为什么需要（2026-12-05）：本轮给 v2 加了「错误横幅可重试」「表格加载态」「模态锁背景滚动」，
// 但只做了 node 单测/源码契约 —— 而仓规硬要求 Web UI 交互必须有 Playwright e2e。这里补上：
//   - 重试按钮在真实 DOM 里能出现、能点、点了会重新请求（且失败态不会被空态掩盖）；
//   - 加载态占位行真的渲染；
//   - 模态打开/关闭时 body 滚动锁成对生效。

import (
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

// TestV2_VolumeListErrorBannerHasWorkingRetry 锁定「卷列表读取失败 ⇒ 横幅带重试 ⇒ 点击重新请求」。
func TestV2_VolumeListErrorBannerHasWorkingRetry(t *testing.T) {
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	var calls int32
	var failing atomic.Bool
	failing.Store(true)
	if err := page.Route("**/api/volumes", func(route playwright.Route) {
		if route.Request().URL() != "" && failing.Load() {
			atomic.AddInt32(&calls, 1)
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusInternalServerError),
				Body:    playwright.String(`{"error":"boom"}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
			return
		}
		atomic.AddInt32(&calls, 1)
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusOK),
			Body:    playwright.String(`{"volumes":[{"name":"demo","type":"local","storage_root":"/tmp/demo"}]}`),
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

	cacheE2EOpenConsoleSection(t, page, baseURL, "volumes")
	if err := waitLoc(page, "#v2-vl-state", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("失败横幅应可见: %v", err)
	}
	// 空态不得同时出现（失败 ≠ 没有卷）。
	if hidden, err := page.Locator("#v2-vl-empty").IsHidden(); err != nil || !hidden {
		t.Fatalf("失败时空态必须隐藏（hidden=%v err=%v）", hidden, err)
	}
	btn := page.Locator("#v2-vl-state button", playwright.PageLocatorOptions{HasText: "重试"})
	if err := waitLoc(page, "#v2-vl-state button", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("失败横幅必须带「重试」按钮: %v", err)
	}
	before := atomic.LoadInt32(&calls)
	failing.Store(false)
	if err := btn.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点击重试: %v", err)
	}
	if err := waitLoc(page, "#v2-vl-body tr", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("重试成功后应渲染卷行: %v", err)
	}
	if after := atomic.LoadInt32(&calls); after <= before {
		t.Fatalf("点击重试必须重新请求（calls %d → %d）", before, after)
	}
	if hidden, err := page.Locator("#v2-vl-state").IsHidden(); err != nil || !hidden {
		t.Fatalf("成功后横幅必须收起（hidden=%v err=%v）", hidden, err)
	}
}

// TestV2_ConsoleTableShowsLoadingPlaceholder 锁定「表格加载前显示加载中占位」（此前是纯空白）。
//
// 做法：让 `/api/volumes` 延迟 600ms 才 fulfill（模拟慢网络）⇒ 页面在这段时间内必须显示占位行。
// 不能用「立即返回」的 mock —— 那会在断言前就把占位替换掉，测不出任何东西。
func TestV2_ConsoleTableShowsLoadingPlaceholder(t *testing.T) {
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	// 用 channel 门控而不是 time.Sleep：把响应挂到测试放行为止（sleep 会吃 sleep 棘轮预算，
	// 且固定时长在慢机上不可靠）。route handler 在自己的 goroutine 里跑 ⇒ 只挂起该请求。
	hold := make(chan struct{})
	if err := page.Route("**/api/volumes", func(route playwright.Route) {
		<-hold
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"volumes":[]}`),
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
	if _, err := page.Goto(baseURL+"/ui/v2/", playwright.PageGotoOptions{Timeout: playwright.Float(10000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := page.Locator(".nav[data-route=console]").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("进入控制台: %v", err)
	}
	// 在 600ms 窗口内轮询：占位行必须出现（「加载中…」）。
	found := false
	for i := 0; i < 12; i++ {
		txt, err := page.Locator("#v2-cs-volumes").TextContent(playwright.LocatorTextContentOptions{Timeout: playwright.Float(200)})
		if err == nil && containsAny(txt, "加载中") {
			found = true
			break
		}
		// 轮询由 Locator 的 200ms 超时自然形成间隔（不用 WaitForTimeout：已弃用且易 flaky）。
	}
	close(hold) // 放行响应
	if !found {
		t.Fatal("慢网络下卷表必须先显示「加载中…」占位（此前是纯空白，与「没有卷」不可区分）")
	}
	// 返回后占位被真实内容替换（空态出现）。
	if err := waitLoc(page, "#v2-cs-volumes-empty", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("数据到达后应显示空态: %v", err)
	}
}

// containsAny 是极简子串判定（避免为一个断言引入 strings 依赖歧义）。
func containsAny(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// TestV2_ModalLocksBodyScroll 锁定「模态打开锁背景滚动、关闭恢复」。
func TestV2_ModalLocksBodyScroll(t *testing.T) {
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if _, err := page.Goto(baseURL+"/ui/v2/", playwright.PageGotoOptions{Timeout: playwright.Float(10000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	// 设置面板是 aria-modal 容器（auto() 会挂 trap ⇒ 顺带加锁）。
	if err := page.Locator("#v2-settings-open").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("打开设置: %v", err)
	}
	if err := waitLoc(page, "#v2-settings", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("设置面板应可见: %v", err)
	}
	overflow, oErr := page.Evaluate(`() => document.body.style.overflow`, nil)
	if oErr != nil {
		t.Fatalf("读取 overflow: %v", oErr)
	}
	if overflow != "hidden" {
		t.Fatalf("模态打开时 body.style.overflow = %v，应为 hidden", overflow)
	}
	// 关闭（Esc 或关闭按钮）。
	if err := page.Locator("#v2-settings-close").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("关闭设置: %v", err)
	}
	if err := waitLoc(page, "#v2-settings", playwright.WaitForSelectorStateHidden, 8000); err != nil {
		t.Fatalf("设置面板应关闭: %v", err)
	}
	after, aErr := page.Evaluate(`() => document.body.style.overflow`, nil)
	if aErr != nil {
		t.Fatalf("读取 overflow: %v", aErr)
	}
	if after == "hidden" {
		t.Fatal("关闭模态后必须解锁背景滚动")
	}
}
