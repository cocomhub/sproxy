// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_volume_refresh_async_e2e_test.go —— 控制台单卷「刷新」走异步 + 轮询 + 在途保护。
//
// 缺陷背景（2026-12-07，人工使用体验）：大卷全量重扫实测 > 5 分钟，而控制台发的是**同步**请求
// ⇒ 用户点一下几分钟没有任何反馈（还会被客户端超时误判为「刷新失败」），于是再点一次 ⇒ 又一轮全量重扫。

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_VolumeRefreshUsesAsyncAndPolling(t *testing.T) {
	t.Parallel()
	var posts int32
	var asyncSeen int32
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	vols := `{"volumes":[{"name":"demo","type":"local","mode":"rw","capacity":0,"used":0,"usage_known":true,"state":"healthy"}]}`
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user"} {
		body := vols
		if pat == "**/api/volumes/user" {
			body = `{"volumes":[]}`
		}
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}
	// 状态端点：第一次 running=true，第二次完成 ⇒ 验证「真的在轮询」。
	var statusCalls int32
	if err := page.Route("**/api/volumes/refresh/status*", func(route playwright.Route) {
		n := atomic.AddInt32(&statusCalls, 1)
		body := `{"running":true}`
		if n >= 2 {
			body = `{"running":false,"message":"卷索引已重建"}`
		}
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route status: %v", err)
	}
	release := make(chan struct{})
	if err := page.Route("**/api/volumes/refresh*", func(route playwright.Route) {
		if route.Request().Method() != "POST" {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"running":false}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
			return
		}
		if strings.Contains(route.Request().URL(), "async=true") {
			atomic.AddInt32(&asyncSeen, 1)
		}
		atomic.AddInt32(&posts, 1)
		<-release
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusAccepted),
			Body:    playwright.String(`{"message":"已开始后台重建"}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route refresh: %v", err)
	}
	for _, pat := range []string{"**/api/ui/prefs", "**/api/stats", "**/api/secrets*"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"prefs":{},"stats":{},"secrets":[]}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	// 卷表在控制台的「卷」子分区（data-cspane=volumes，hash #/console/volumes）。
	if _, err := page.Goto(baseURL+"/ui/v2/#/console/volumes", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-vl-body tr [data-action=refresh]", playwright.WaitForSelectorStateVisible, 10000); err != nil {
		t.Fatalf("卷刷新按钮未渲染: %v", err)
	}
	btn := page.Locator("#v2-vl-body tr [data-action=refresh]").First()
	if err := btn.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("首次点击: %v", err)
	}
	if dis, err := btn.IsDisabled(); err != nil || !dis {
		t.Fatalf("在途期间刷新按钮应 disabled（err=%v）", err)
	}
	// 连点两次（在途期间）—— 不应产生第二次 POST。
	for i := 0; i < 2; i++ {
		_ = btn.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(1500), Force: playwright.Bool(true)})
	}
	close(release)
	waitTextVisible(t, page, "#v2-toasts", "卷索引已重建", 15000)
	if n := atomic.LoadInt32(&posts); n != 1 {
		t.Fatalf("连点只应发出 1 次刷新请求，实际 %d 次", n)
	}
	if n := atomic.LoadInt32(&asyncSeen); n != 1 {
		t.Fatalf("单卷刷新必须带 async=true（否则同步等待会超时误判），实际 %d/%d", n, posts)
	}
	if n := atomic.LoadInt32(&statusCalls); n < 2 {
		t.Fatalf("应轮询状态直到完成（实际只查了 %d 次）", n)
	}
}
