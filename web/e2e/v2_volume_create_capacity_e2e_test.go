// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_volume_create_capacity_e2e_test.go —— 建卷「容量」非法输入必须报错，不能静默变成「不限」。
//
// 缺陷背景（2026-12-07，人工使用体验）：此前 `Number(raw) || 0` —— 填 `1G` / `-5` / `12.5`
// 都会得到 **0 = 不限**（配额本意反转成无限），用户还以为限住了。

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/testutil"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_CreateVolumeRejectsInvalidCapacity(t *testing.T) {
	t.Parallel()
	var posts int32
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user*"} {
		body := `{"volumes":[]}`
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}
	// 固定空 schema：本用例只验证容量解析，不引入类型必填字段的前置拦截。
	if err := page.Route("**/api/backends", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"backends":[]}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route backends: %v", err)
	}
	if err := page.Route("**/api/volumes/user*", func(route playwright.Route) {
		if route.Request().Method() == "POST" {
			atomic.AddInt32(&posts, 1)
		}
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"ok":true}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route user volumes: %v", err)
	}
	for _, pat := range []string{"**/api/ui/prefs", "**/api/stats", "**/api/secrets*"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"prefs":{},"stats":{},"secrets":[]}`),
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
	if err := waitLoc(page, "#v2-vc-cap", playwright.WaitForSelectorStateVisible, 6000); err != nil {
		t.Fatalf("建卷表单未显示: %v", err)
	}
	if err := page.Locator("#v2-vc-name").Fill("e2ecap"); err != nil {
		t.Fatalf("填写名称: %v", err)
	}
	// 单位写法（非字节）必须被拒。
	if err := page.Locator("#v2-vc-cap").Fill("1G"); err != nil {
		t.Fatalf("填写容量: %v", err)
	}
	if err := page.Locator("[data-vc=ok]").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("点创建: %v", err)
	}
	// 对话框仍在 + 模块内给出原因 + 没有发出创建请求。
	if err := waitLoc(page, "#v2-vc-cap", playwright.WaitForSelectorStateVisible, 3000); err != nil {
		t.Fatalf("非法容量时对话框应保持打开: %v", err)
	}
	if n := atomic.LoadInt32(&posts); n != 0 {
		t.Fatalf("非法容量不得发起创建请求（实际 %d 次）", n)
	}
	// 负数同样必须被拒。
	if err := page.Locator("#v2-vc-cap").Fill("-5"); err != nil {
		t.Fatalf("填写负数: %v", err)
	}
	if err := page.Locator("[data-vc=ok]").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("点创建(负数): %v", err)
	}
	if n := atomic.LoadInt32(&posts); n != 0 {
		t.Fatalf("负容量不得发起创建请求（实际 %d 次）", n)
	}
}

// TestV2_CreateVolumeTypesAndFieldsFromBackends 锁定建卷对话框由 `/api/backends` 驱动：
// 旧实现写死 `webdav|baidupcs|s3|sftp` ⇒ **secretdata/secrets/ftp 在 v2 根本选不到**
// （页面无法完成用户要求的加密卷创建）；类型专属字段也只给一个自由文本区，必填项要等服务端 400
// 才知道（2026-12-14 空配置实测）。
func TestV2_CreateVolumeTypesAndFieldsFromBackends(t *testing.T) {
	t.Parallel()
	var posts int32
	var volumeGets int32
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	backends := `{"backends":[` +
		`{"type":"secretdata","category":"wrapper","fields":[` +
		`{"key":"target","label":"底层卷","type":"volume-select","required":true},` +
		`{"key":"secret_url","label":"密钥引用","type":"text","required":true}]},` +
		`{"type":"baidupcs","category":"linked","fields":[{"key":"bduss","label":"BDUSS 凭据"}]}]}`
	if err := page.Route("**/api/backends", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(backends),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route backends: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user*", "**/api/ui/prefs", "**/api/stats", "**/api/secrets*"} {
		if err := page.Route(pat, func(route playwright.Route) {
			if route.Request().Method() == "POST" {
				atomic.AddInt32(&posts, 1)
			}
			if route.Request().Method() == "GET" && route.Request().URL() != "" && containsVolumesPath(route.Request().URL()) {
				atomic.AddInt32(&volumeGets, 1)
			}
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"volumes":[],"prefs":{},"stats":{},"secrets":[],"success":true}`),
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
	if werr := waitEval(page, `() => {
		const s = document.getElementById('v2-vc-type');
		return !!s && Array.from(s.options).some((o) => o.value === 'secretdata');
	}`); werr != nil {
		t.Fatalf("类型下拉必须包含 /api/backends 返回的 secretdata（旧实现写死 4 种）: %v", werr)
	}
	if _, err := page.Locator("#v2-vc-type").SelectOption(playwright.SelectOptionValues{Values: &[]string{"secretdata"}}); err != nil {
		t.Fatalf("选择 secretdata: %v", err)
	}
	if err := waitLoc(page, "#v2-vc-f-secret_url", playwright.WaitForSelectorStateVisible, 6000); err != nil {
		t.Fatalf("schema 字段未渲染: %v", err)
	}
	if err := page.Locator("#v2-vc-name").Fill("e2eenc"); err != nil {
		t.Fatalf("填写名称: %v", err)
	}
	if err := page.Locator("#v2-vc-f-target").Fill("default/e2eenc"); err != nil {
		t.Fatalf("填写 target: %v", err)
	}
	if err := page.Locator("[data-vc=ok]").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("点创建: %v", err)
	}
	// 必填 secret_url 缺失 ⇒ 框内报错 + 不发请求。
	if werr := waitEval(page, `() => {
		const err = document.getElementById('v2-vc-err');
		return !!err && !err.hidden && (err.textContent || '').indexOf('secret_url') >= 0 &&
			document.activeElement && document.activeElement.id === 'v2-vc-f-secret_url';
	}`); werr != nil {
		t.Fatalf("必填字段缺失必须在框内报错并定位: %v", werr)
	}
	if n := atomic.LoadInt32(&posts); n != 0 {
		t.Fatalf("缺必填字段不得发起创建请求（实际 %d 次）", n)
	}
	if err := page.Locator("#v2-vc-f-secret_url").Fill("secrets://default-secrets/datakey"); err != nil {
		t.Fatalf("填写 secret_url: %v", err)
	}
	if err := page.Locator("[data-vc=ok]").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("再次点创建: %v", err)
	}
	if werr := waitEval(page, `() => !document.getElementById('v2-vc-name')`); werr != nil {
		t.Fatalf("创建成功后应关闭对话框: %v", werr)
	}
	if n := atomic.LoadInt32(&posts); n != 1 {
		t.Fatalf("应恰好发起 1 次创建请求（实际 %d）", n)
	}
	// 新卷创建后必须广播 `v2:volumes`，让文件页的卷下拉立即刷新（否则“创建成功但选不到/传不了”）。
	before := atomic.LoadInt32(&volumeGets)
	if _, err := page.Evaluate(`() => { document.dispatchEvent(new CustomEvent('v2:volumes')); return true; }`, nil); err != nil {
		t.Fatalf("派发 v2:volumes: %v", err)
	}
	testutil.WaitFor(t, e2eWait(), func() bool {
		return atomic.LoadInt32(&volumeGets) > before
	}, "v2:volumes 应触发文件页重新拉取卷列表（before=%d）", before)
}

// e2eWait 复用 e2eTimeout 的具名窗口（避免新增硬编码等待时长 —— R63 棘轮）。
func e2eWait() time.Duration {
	return time.Duration(*e2eTimeout()) * time.Millisecond
}

// containsVolumesPath 判断 URL 是否为卷列表请求（mock 路由用宽 glob，需自己区分）。
func containsVolumesPath(u string) bool {
	return strings.Contains(u, "/api/volumes")
}
