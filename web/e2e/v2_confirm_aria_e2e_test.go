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
	"strings"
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
	if err := page.Locator("#v2-sec-create").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("点创建: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm-input", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("确认框未出现: %v", err)
	}
	// 非法 secret 名（含空格）⇒ validate 返回错误文案。
	if err := page.Locator("#v2-confirm-input").Fill("bad name!"); err != nil {
		t.Fatalf("填入非法名: %v", err)
	}
	if err := page.Locator("#v2-confirm [data-act=ok]").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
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
	if err := page.Locator("#v2-confirm [data-act=cancel]").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("取消: %v", err)
	}
}

// TestV2_ConfirmShowHasCopyButton 锁「只读展示框（一次性 Secret/配置片段）提供复制按钮」：
// 确认/输入模式隐藏；show 模式显示；焦点在复制按钮上按 Enter 不得关掉对话框（原生点击处理）。
func TestV2_ConfirmShowHasCopyButton(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	if err := page.Route("**/api/secrets", func(route playwright.Route) {
		if route.Request().Method() == "POST" {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"name":"demo","value":"SECRET-ONE-TIME-123"}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
			return
		}
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"secrets":[]}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route secrets: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user", "**/api/secrets/*"} {
		if err := page.Route(pat, func(route playwright.Route) {
			body := `{"volumes":[]}`
			if strings.Contains(pat, "secrets") {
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
	if err := page.Locator("#v2-sec-create").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("点创建: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm-input", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("确认框未出现: %v", err)
	}
	if _, err := page.Evaluate(`() => {
		const c = document.getElementById('v2-confirm-copy');
		if (!c || !c.hidden) { throw new Error('输入模式不应显示复制按钮'); }
		return true;
	}`, nil); err != nil {
		t.Fatalf("输入模式复制按钮应隐藏: %v", err)
	}
	if err := page.Locator("#v2-confirm-input").Fill("demo"); err != nil {
		t.Fatalf("填名称: %v", err)
	}
	if err := page.Locator("#v2-confirm [data-act=ok]").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("提交: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm-copy", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("只读展示框应显示复制按钮: %v", err)
	}
	val, err := page.Locator("#v2-confirm-input").InputValue()
	if err != nil || val != "SECRET-ONE-TIME-123" {
		t.Fatalf("只读展示值 = %q (%v), want SECRET-ONE-TIME-123", val, err)
	}
	// 聚焦复制按钮并按 Enter：对话框不得被关掉（Enter 让原生点击/复制处理）。
	if err := page.Locator("#v2-confirm-copy").Focus(); err != nil {
		t.Fatalf("聚焦复制: %v", err)
	}
	if err := page.Keyboard().Press("Enter"); err != nil {
		t.Fatalf("按 Enter: %v", err)
	}
	if err := waitEval(page, `() => document.getElementById('v2-confirm').hidden === false`); err != nil {
		t.Fatalf("焦点在复制按钮按 Enter 不应关闭展示框: %v", err)
	}
}
