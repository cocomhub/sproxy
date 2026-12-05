// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_confirm_aria_e2e_test.go —— 确认框的**字段校验错误**必须能被读屏关联（真实浏览器断言）。
//
// 缺陷背景（2026-12-05）：`#v2-confirm-err` 只是一段 `class="muted"` 文本 —— 没有 live region
// （读屏不播报），输入框也没有 `aria-invalid` / `aria-describedby`（读屏不知道是哪个字段错了）。
// 用户（尤其键盘/读屏）点「创建」后看起来"什么都没发生"。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

// TestV2_ConfirmFieldErrorIsAnnouncedAndLinked 锁「校验失败 ⇒ alert + aria-invalid + describedby」。
func TestV2_ConfirmFieldErrorIsAnnouncedAndLinked(t *testing.T) {
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	// 卷页需要的基础数据（空集合即可，只要页面能渲染出「创建随机密钥」按钮）。
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user", "**/api/secrets*"} {
		if err := page.Route(pat, func(route playwright.Route) {
			body := `{"volumes":[]}`
			if pat == "**/api/secrets*" {
				body = `{"secrets":[]}`
			}
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	cacheE2EOpenConsoleSection(t, page, baseURL, "volumes")
	if err := waitLoc(page, "#v2-sec-create", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("「创建随机密钥」按钮未出现: %v", err)
	}
	if err := page.Locator("#v2-sec-create").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点创建: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm-input", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("确认框未出现: %v", err)
	}
	// 非法 secret 名（含空格）⇒ validate 返回错误文案。
	if err := page.Locator("#v2-confirm-input").Fill("bad name!"); err != nil {
		t.Fatalf("填入非法名: %v", err)
	}
	if err := page.Locator("#v2-confirm [data-act=ok]").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点确定: %v", err)
	}
	// 错误必须可见且带 role=alert（读屏会立即播报）。
	if err := waitLoc(page, "#v2-confirm-err", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("校验错误未显示: %v", err)
	}
	raw, err := page.Evaluate(`() => {
		const err = document.querySelector('#v2-confirm-err');
		const input = document.querySelector('#v2-confirm-input');
		return {
			role: err ? err.getAttribute('role') : '',
			live: err ? err.getAttribute('aria-live') : '',
			invalid: input ? input.getAttribute('aria-invalid') : '',
			describedby: input ? input.getAttribute('aria-describedby') : ''
		};
	}`, nil)
	if err != nil {
		t.Fatalf("读取 aria: %v", err)
	}
	m, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("aria 数据 = %v", raw)
	}
	if s, _ := m["role"].(string); s != "alert" {
		t.Fatalf("错误块 role = %q，应为 alert（否则读屏不播报）", s)
	}
	if s, _ := m["live"].(string); s != "assertive" {
		t.Fatalf("错误块 aria-live = %q，应为 assertive", s)
	}
	if s, _ := m["invalid"].(string); s != "true" {
		t.Fatalf("输入框 aria-invalid = %q，应为 true（否则读屏不知道哪个字段错了）", s)
	}
	if s, _ := m["describedby"].(string); s != "v2-confirm-err" {
		t.Fatalf("输入框 aria-describedby = %q，应指向错误块 id", s)
	}
	// 关掉框（取消）以便清理。
	if err := page.Locator("#v2-confirm [data-act=cancel]").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("取消: %v", err)
	}
}
