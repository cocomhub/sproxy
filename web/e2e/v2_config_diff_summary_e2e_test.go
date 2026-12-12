// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_config_diff_summary_e2e_test.go —— 配置保存的「提交了哪些字段」与「不得提交幽灵字段」
// （2026-12-11 实测）。
//
// 缺陷：服务端 `/api/config` 对未配置项返回空串（如 `log_format: ""`），而表单显示默认值 `text`。
// `fill()` 以前拿**原始 JSON** 当基线 ⇒ diff 把「没配置」误判成改动：只改日志级别，PUT 里却带上了
// `log_format: "text"`。修法：基线取 `collect()`（表单规范化值）；保存成功后横幅/toast 列出字段。

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_ConfigSaveSubmitsOnlyTouchedFields(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	// 服务端风格：未配置的 log_format 返回空串（表单默认 text）。
	cfg := `{"log_level":"info","log_format":"","max_upload_bytes":1073741824,"rate_limit_requests":10,"rate_limit_window":"1s"}`
	if err := page.Route("**/api/config", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(cfg),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route config: %v", err)
	}
	putBody := make(chan string, 1)
	if err := page.Route("**/api/config", func(route playwright.Route) {
		if route.Request().Method() != "PUT" {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(cfg),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
			return
		}
		b, _ := route.Request().PostDataBuffer()
		if b == nil {
			b = []byte{}
		}
		select {
		case putBody <- string(b):
		default:
		}
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"success":true}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route config(PUT): %v", err)
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/system/config"); err != nil {
		t.Fatalf("打开配置分区: %v", err)
	}
	if err := waitLoc(page, "#v2-cfg-log-level", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("配置表单未渲染: %v", err)
	}
	// 等**表单真正回填完成**再动手：`fill()` 会用 collect() 建立基线；只等元素可见不够
	// （HTML 里元素本来就在，批量并行时可能在 fill 之前就点了保存 ⇒ 基线为 null ⇒ PUT 不来/带全字段）。
	if werr := waitEval(page, `() => {
		const f = document.getElementById('v2-cfg-log-format');
		const lvl = document.getElementById('v2-cfg-log-level');
		return !!f && !!lvl && f.value === 'text' && lvl.value === 'info';
	}`); werr != nil {
		t.Fatalf("配置表单未完成回填: %v", werr)
	}
	// 只改「日志级别」。
	if _, err := page.Evaluate(`() => {
		const sel = document.getElementById('v2-cfg-log-level');
		sel.value = 'debug';
		sel.dispatchEvent(new Event('change', { bubbles: true }));
		return true;
	}`, nil); err != nil {
		t.Fatalf("改日志级别: %v", err)
	}
	if err := page.Locator("#v2-cfg-save").Click(); err != nil {
		t.Fatalf("点保存: %v", err)
	}

	// **先等「保存成功」在页面可见**（横幅只在 PUT 成功后写），再读抓到的请求体：
	// 这样不需要任何硬编码等待窗口（archcheck 的等待窗口棘轮只减不增），也不会有批次快慢导致的竞态。
	if werr := waitEval(page, `() => {
		const banner = document.querySelector('[data-cspane="config"] .banner');
		const txt = banner ? (banner.textContent || '').replace(/\s+/g, ' ').trim() : '';
		return txt.indexOf('已提交') >= 0;
	}`); werr != nil {
		m, _ := page.Evaluate(`() => { const b = document.querySelector('[data-cspane="config"] .banner'); return b ? b.textContent.replace(/\s+/g, ' ').trim() : null; }`, nil)
		t.Fatalf("保存未成功（横幅无「已提交」）：%v / %v", m, werr)
	}
	var body string
	select {
	case body = <-putBody:
	default:
	}
	if body == "" {
		t.Fatalf("没有观察到 PUT /api/config 请求体")
	}
	var sent map[string]any
	if err := json.Unmarshal([]byte(body), &sent); err != nil {
		t.Fatalf("解析 PUT 体: %v（原文 %s）", err, body)
	}
	if _, has := sent["log_format"]; has {
		t.Fatalf("不得提交用户没碰过的字段（幽灵字段 log_format），实际提交：%s", body)
	}
	if sent["log_level"] != "debug" {
		t.Fatalf("应只提交 log_level=debug，实际：%s", body)
	}

	// ② 横幅/提示必须说明提交了哪些字段。
	if werr := waitEval(page, `() => {
		const banner = document.querySelector('[data-cspane="config"] .banner');
		const txt = banner ? (banner.textContent || '').replace(/\s+/g, ' ').trim() : '';
		return txt.indexOf('已提交') >= 0 && txt.indexOf('日志级别') >= 0 && txt.indexOf('1 个字段') >= 0;
	}`); werr != nil {
		m, _ := page.Evaluate(`() => { const b = document.querySelector('[data-cspane="config"] .banner'); return b ? b.textContent.replace(/\s+/g, ' ').trim() : null; }`, nil)
		t.Fatalf("保存后应列出已提交字段（实际 %v）: %v", m, werr)
	}
}
