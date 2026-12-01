// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// cache_grid_theme_e2e_test.go —— 网格状态色**在浅色主题下必须可区分**（真浏览器计算样式）。
//
// 回归背景（2026-12-01 用户反馈）：v2 浅色主题下网格「不同状态颜色都很黑」——因为
// `.pg-*` 状态色硬编码了深色底（#12351f/#1a1f26/…），与 v2 主题 token 无关。
// 本用例断言「各状态的计算背景色互不相同且亮度足够高」，锁死回归。
package e2e

import (
	"strconv"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

// parseRGB 解析浏览器计算出的背景色为 0..1 浮点三元组（解析失败返回 ok=false）。
//
// 现代 Chromium 对 `color-mix()` 结果返回 `color(srgb r g b)`（0..1 浮点）；传统写法返回
// `rgb(r, g, b)` / `rgba(...)`（0..255）。两种都必须支持，否则断言会"解析失败"而不是
// 真正校验颜色。
func parseRGB(s string) (r, g, b float64, ok bool) {
	inner := s
	if i := strings.Index(inner, "("); i >= 0 {
		inner = inner[i+1:]
	}
	inner = strings.TrimSuffix(strings.TrimSpace(inner), ")")
	parts := strings.Fields(strings.ReplaceAll(inner, ",", " "))
	normalized := strings.HasPrefix(strings.TrimSpace(s), "color(")
	vals := make([]float64, 0, 4)
	for _, p := range parts {
		if strings.Contains(p, "/") {
			continue // 透明度分隔（如 `0.5 / 0.3`）
		}
		v, err := strconv.ParseFloat(strings.TrimSuffix(p, "%"), 64)
		if err != nil {
			continue
		}
		if strings.HasSuffix(p, "%") {
			v /= 100
		}
		vals = append(vals, v)
	}
	if len(vals) < 3 {
		return 0, 0, 0, false
	}
	r, g, b = vals[0], vals[1], vals[2]
	if !normalized {
		// rgb() 形态是 0..255；color(srgb) 形态已是 0..1。
		r, g, b = r/255, g/255, b/255
	}
	return r, g, b, true
}

// TestCacheGrid_StateColorsDistinctInLightTheme 锁定浅色主题下 5 种状态底色互不相同且不「发黑」。
func TestCacheGrid_StateColorsDistinctInLightTheme(t *testing.T) {
	// sproxy:serial: Playwright 浏览器 fixture 共享页面/路由拦截状态，串行更稳。
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	if _, err := page.Goto(baseURL+"/ui/v2/", playwright.PageGotoOptions{Timeout: playwright.Float(10000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	// 强制浅色主题（v2 支持 data-theme 覆盖）。
	if _, err := page.Evaluate(`() => {
		document.documentElement.setAttribute('data-theme', 'light');
		const host = document.createElement('div');
		host.id = 'pg-probe';
		host.style.cssText = 'position:fixed;left:-9999px;top:0';
		['pg-done','pg-partial','pg-active','pg-pending','pg-failed'].forEach(function (c) {
			const d = document.createElement('div');
			d.className = 'pg-cell ' + c;
			d.id = 'probe-' + c;
			host.appendChild(d);
		});
		document.body.appendChild(host);
	}`, nil); err != nil {
		t.Fatalf("注入探针: %v", err)
	}

	seen := map[string]string{}
	for _, cls := range []string{"pg-done", "pg-partial", "pg-active", "pg-pending", "pg-failed"} {
		bg, err := page.Evaluate(`(id) => {
			const el = document.getElementById(id);
			return el ? getComputedStyle(el).backgroundColor : '';
		}`, "probe-"+cls)
		if err != nil {
			t.Fatalf("读取 %s 背景: %v", cls, err)
		}
		s := bg.(string)
		r, g, b, ok := parseRGB(s)
		if !ok {
			t.Fatalf("%s 背景色无法解析: %q", cls, s)
		}
		// 亮度下限：浅色主题下若沿用深色底（如 #1a1f26），亮度会 < 0.25。
		lum := 0.2126*r + 0.7152*g + 0.0722*b
		if lum < 0.6 {
			t.Fatalf("%s 背景过暗（lum=%.2f ≤ 0.6，疑似沿用深色硬编码）: %s", cls, lum, s)
		}
		if prev, dup := seen[s]; dup {
			t.Fatalf("%s 与 %s 背景色相同（%s）⇒ 状态不可区分", cls, prev, s)
		}
		seen[s] = cls
	}
}
