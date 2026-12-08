// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_config_input_strict_e2e_test.go —— 配置页数字输入填错必须报错，不能静默丢弃/归零。
//
// 缺陷背景（2026-12-07，人工使用体验）：
//   - 带宽/上限填 `1G` ⇒ 字段被**静默丢弃**（保存提示「没有需要保存的变更」/ 与其它改动一起保存时悄悄没生效）；
//   - 限流请求数填 `abc` ⇒ `Number(raw)||0` 得到 **0 = 关闭限流**（安全能力被静默关掉）。

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_ConfigRejectsInvalidNumbers(t *testing.T) {
	t.Parallel()
	var puts int32
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	cfg := `{"max_storage_bytes":0,"max_upload_bytes":1048576,"max_file_meta_bytes":65536,` +
		`"rate_limit_requests":0,"rate_limit_window":"","log_level":"info","log_format":"text","log_file":"","web_tunnel":false}`
	if err := page.Route("**/api/config", func(route playwright.Route) {
		if route.Request().Method() == "PUT" {
			atomic.AddInt32(&puts, 1)
		}
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(cfg),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route config: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user", "**/api/ui/prefs", "**/api/stats", "**/api/secrets*"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"volumes":[],"prefs":{},"stats":{},"secrets":[]}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/#/console", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	// 配置分区：先点分区栏（窄屏折叠），再选「配置」。
	if err := page.Locator("#v2-cs-nav-toggle").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("展开分区栏: %v", err)
	}
	if err := page.Locator("[data-cs=config]").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("切到配置分区: %v", err)
	}
	if err := waitLoc(page, "#v2-cfg-save", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("配置分区未显示: %v", err)
	}
	// ① 上传上限填单位写法 ⇒ 必须报错且不发 PUT。
	if err := page.Locator("#v2-cfg-max-upload").Fill("1G"); err != nil {
		t.Fatalf("填写上传上限: %v", err)
	}
	if err := page.Locator("#v2-cfg-save").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点保存(上传上限): %v", err)
	}
	if n := atomic.LoadInt32(&puts); n != 0 {
		t.Fatalf("非法上传上限不得发出 PUT（实际 %d 次）", n)
	}
	bannerText, _ := page.Locator("#v2-cfg-state").TextContent()
	if !strings.Contains(bannerText, "上传上限") {
		t.Fatalf("应在上传上限处提示原因: %q", bannerText)
	}
	// ② 限流请求数填非法文本 ⇒ 不能变成 0（关闭限流）。
	if err := page.Locator("#v2-cfg-max-upload").Fill(""); err != nil {
		t.Fatalf("清空上传上限: %v", err)
	}
	if err := page.Locator("#v2-cfg-rl-req").Fill("abc"); err != nil {
		t.Fatalf("填写限流请求数: %v", err)
	}
	if err := page.Locator("#v2-cfg-save").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点保存(限流): %v", err)
	}
	if n := atomic.LoadInt32(&puts); n != 0 {
		t.Fatalf("非法限流请求数不得发出 PUT（实际 %d 次）", n)
	}
	bannerText2, _ := page.Locator("#v2-cfg-state").TextContent()
	if !strings.Contains(bannerText2, "限流请求数") {
		t.Fatalf("应提示限流请求数非法: %q", bannerText2)
	}
}
