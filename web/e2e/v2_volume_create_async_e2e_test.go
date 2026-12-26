// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_volume_create_async_e2e_test.go —— 用户卷后台创建（远程加密卷首次扫描可能数分钟）：
// 前端必须走 `POST /api/volumes/user?async=true`，扫描期间显示「扫描中…」临时行并轮询
// `GET /api/volumes/user/status`，完成后刷新出正式卷、移除临时行。

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_CreateUserVolumeAsyncShowsScanningThenReady(t *testing.T) {
	t.Parallel()
	var posts int32
	var asyncSeen int32
	var statusCalls int32
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	backends := `{"backends":[{"type":"webdav","fields":[{"key":"url","label":"URL","type":"text","required":true}]}]}`
	if err := page.Route("**/api/backends", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(backends),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route backends: %v", err)
	}
	if err := page.Route("**/api/volumes/user**", func(route playwright.Route) {
		url := route.Request().URL()
		if strings.Contains(url, "/api/volumes/user/status") {
			n := atomic.AddInt32(&statusCalls, 1)
			body := `{"success":true,"name":"slowvol","running":true,"message":"正在后台创建用户卷（扫描中）: slowvol"}`
			if n >= 2 {
				body = `{"success":true,"name":"slowvol","running":false,"message":"用户卷创建成功: slowvol","status_code":200}`
			}
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
			return
		}
		if route.Request().Method() == "POST" {
			atomic.AddInt32(&posts, 1)
			if strings.Contains(url, "async=true") {
				atomic.AddInt32(&asyncSeen, 1)
			}
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusAccepted),
				Body:    playwright.String(`{"success":true,"name":"slowvol","running":true,"message":"已开始后台创建用户卷（扫描中）"}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
			return
		}
		// 列表：扫描完成（statusCalls>=2）后才出现正式卷；之前为空（服务端扫描中不入库）。
		body := `{"volumes":[]}`
		if atomic.LoadInt32(&statusCalls) >= 2 {
			body = `{"volumes":[{"name":"slowvol","type":"webdav","capacity":0,"usage":0,"state":"active"}]}`
		}
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route user volumes: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/ui/prefs", "**/api/stats", "**/api/secrets*", "**/api/quota*", "**/api/cache/pools"} {
		body := `{"volumes":[],"prefs":{},"stats":{},"secrets":[],"pools":[]}`
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/#/system/volumes", playwright.PageGotoOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := page.Locator("#v2-vl-create").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("打开建卷对话框: %v", err)
	}
	if _, err := page.Locator("#v2-vc-type").SelectOption(playwright.SelectOptionValues{Values: &[]string{"webdav"}}); err != nil {
		t.Fatalf("选择 webdav: %v", err)
	}
	if err := waitLoc(page, "#v2-vc-f-url", playwright.WaitForSelectorStateVisible, 6000); err != nil {
		t.Fatalf("schema 字段未渲染: %v", err)
	}
	if err := page.Locator("#v2-vc-name").Fill("slowvol"); err != nil {
		t.Fatalf("填名称: %v", err)
	}
	if err := page.Locator("#v2-vc-f-url").Fill("https://example.com/dav"); err != nil {
		t.Fatalf("填 url: %v", err)
	}
	if err := page.Locator("[data-vc=ok]").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("点创建: %v", err)
	}
	// 对话框关闭 + 用户卷列表出现「扫描中…」临时行（卷尚未入库）。
	if werr := waitEval(page, `() => {
		const b = document.getElementById('v2-vl-user-body');
		return !document.getElementById('v2-vc-name') && !!b && (b.textContent || '').indexOf('扫描中…') >= 0;
	}`); werr != nil {
		t.Fatalf("应显示扫描中临时行: %v", werr)
	}
	if n := atomic.LoadInt32(&posts); n != 1 {
		t.Fatalf("应只发 1 次创建请求，实际 %d", n)
	}
	if n := atomic.LoadInt32(&asyncSeen); n != 1 {
		t.Fatalf("创建请求必须带 async=true，实际 %d", n)
	}
	// 轮询完成后：临时行移除，正式卷出现（无「扫描中…」）。
	if werr := waitEval(page, `() => {
		const b = document.getElementById('v2-vl-user-body');
		const t = b ? (b.textContent || '') : '';
		return t.indexOf('slowvol') >= 0 && t.indexOf('扫描中…') < 0 && t.indexOf('webdav') >= 0;
	}`); werr != nil {
		t.Fatalf("轮询完成后应显示正式卷: %v", werr)
	}
	if n := atomic.LoadInt32(&statusCalls); n < 2 {
		t.Fatalf("应轮询状态直到完成（实际 %d 次）", n)
	}
}

// TestV2_UserVolumeScanningStateAutoRefresh 锁启动恢复的后台扫描卷（GET /api/volumes/user
// 返回 state=scanning）：控制台显示「扫描中…」，无需手工刷新；后台完成后自动轮询刷新为可用。
func TestV2_UserVolumeScanningStateAutoRefresh(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	var active atomic.Bool
	var userGets int32
	if err := page.Route("**/api/volumes/user**", func(route playwright.Route) {
		atomic.AddInt32(&userGets, 1)
		state := "scanning"
		if active.Load() {
			state = "active"
		}
		body := `{"volumes":[{"name":"bootvol","type":"webdav","capacity":0,"usage":0,"state":"` + state + `"}]}`
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route user volumes: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/ui/prefs", "**/api/stats", "**/api/secrets*", "**/api/quota*"} {
		body := `{"volumes":[],"prefs":{},"stats":{},"secrets":[]}`
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}
	if _, err := page.Goto(baseURL+"/ui/v2/#/system/volumes", playwright.PageGotoOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if werr := waitEval(page, `() => {
		const b = document.getElementById('v2-vl-user-body');
		const t = b ? (b.textContent || '') : '';
		return t.indexOf('bootvol') >= 0 && t.indexOf('扫描中…') >= 0;
	}`); werr != nil {
		t.Fatalf("启动扫描中卷应显示扫描中… 临时状态: %v", werr)
	}
	// 后台恢复完成：下一次自动轮询应把行刷新为可用（无手工点击）。
	active.Store(true)
	if werr := waitEval(page, `() => {
		const b = document.getElementById('v2-vl-user-body');
		const t = b ? (b.textContent || '') : '';
		return t.indexOf('bootvol') >= 0 && t.indexOf('扫描中…') < 0;
	}`); werr != nil {
		t.Fatalf("扫描完成应自动刷新为可用（无需手工刷新）: %v", werr)
	}
	if n := atomic.LoadInt32(&userGets); n < 2 {
		t.Fatalf("应自动重拉用户卷列表（实际 %d 次）", n)
	}
}
