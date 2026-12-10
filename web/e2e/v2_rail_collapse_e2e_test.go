// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_rail_collapse_e2e_test.go —— 折叠左栏的可见性/可访问性契约。
//
// 缺陷背景（2026-12-10 真实浏览器实测）：`data-i18n` 挂在 `<button class="rail-item">` 上
// （`applyTexts` 用 `textContent=`）⇒ 首次应用语言就把 `<span class="rail-ico">` 与
// `<span class="rail-txt">` 一起删掉；折叠成 56px 后**整条左栏变成一排空白按钮**。
// 同时折叠按钮只有 `«` 字形 + title，没有 aria-label（读屏念符号或没有名字），
// 且折叠后字形仍是 `«`（看不出点了会展开）。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_RailCollapsedKeepsIconsAndAccessibleName(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1440, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	for _, pat := range []string{"**/api/shares*", "**/api/issues*"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"shares":[],"items":[]}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}
	if _, err := page.Goto(baseURL + "/ui/v2/#/console"); err != nil {
		t.Fatalf("打开控制台: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-nav", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("左栏未渲染: %v", err)
	}

	// ① 每项都有「图标 + 文案」两个 span（被 i18n 清空过就只剩一个文本节点）。
	got, err := page.Evaluate(`() => {
		const items = [...document.querySelectorAll('#v2-cs-nav [data-cs]')];
		return items.map((b) => ({
			cs: b.getAttribute('data-cs'),
			ico: !!(b.querySelector('.rail-ico') && b.querySelector('.rail-ico').textContent.trim()),
			txt: !!(b.querySelector('.rail-txt') && b.querySelector('.rail-txt').textContent.trim()),
			buttonI18n: b.hasAttribute('data-i18n'),
		}));
	}`, nil)
	if err != nil {
		t.Fatalf("读取左栏项: %v", err)
	}
	list, _ := got.([]interface{})
	if len(list) == 0 {
		t.Fatalf("左栏没有分区项")
	}
	for _, raw := range list {
		m, _ := raw.(map[string]interface{})
		if m["ico"] != true {
			t.Fatalf("分区 %v 的图标 span 丢失（data-i18n 挂在按钮上会把它删掉）：%v", m["cs"], m)
		}
		if m["txt"] != true {
			t.Fatalf("分区 %v 的文案 span 丢失：%v", m["cs"], m)
		}
		if m["buttonI18n"] == true {
			t.Fatalf("分区 %v 的按钮上不应有 data-i18n（会删掉图标）", m["cs"])
		}
	}

	// ② 折叠：图标必须仍然可见（文案隐藏），按钮 aria-label/字形/aria-expanded 随状态翻转。
	btn := page.Locator("#v2-cs-rail-collapse")
	before, err := btn.Evaluate(`(b) => ({ label: b.getAttribute('aria-label'), expanded: b.getAttribute('aria-expanded'), glyph: b.textContent.trim() })`, nil)
	if err != nil {
		t.Fatalf("读折叠按钮: %v", err)
	}
	b0, _ := before.(map[string]interface{})
	if lbl, _ := b0["label"].(string); !strings.Contains(lbl, "收起") {
		t.Fatalf("展开态折叠按钮的 aria-label 应说明「收起侧栏」，实际 %q", lbl)
	}
	if b0["expanded"] != "true" {
		t.Fatalf("展开态 aria-expanded 应为 true，实际 %v", b0["expanded"])
	}

	if cerr := btn.Click(); cerr != nil {
		t.Fatalf("点击折叠: %v", cerr)
	}
	if werr := waitEval(page, `() => {
		const nav = document.getElementById('v2-cs-nav');
		const icos = [...nav.querySelectorAll('.rail-ico')];
		const txts = [...nav.querySelectorAll('.rail-txt')];
		return nav.getBoundingClientRect().width < 80 && icos.length > 0 &&
			icos.every((e) => e.offsetParent !== null) && txts.every((e) => e.offsetParent === null);
	}`); err != nil {
		w, _ := page.Evaluate(`() => Math.round(document.getElementById('v2-cs-nav').getBoundingClientRect().width)`, nil)
		vis, _ := page.Evaluate(`() => [...document.querySelectorAll('#v2-cs-nav .rail-ico')].filter((e) => e.offsetParent !== null).length`, nil)
		t.Fatalf("折叠后应只剩图标（宽度 %v，可见图标 %v）: %v", w, vis, werr)
	}
	after, err := btn.Evaluate(`(b) => ({ label: b.getAttribute('aria-label'), expanded: b.getAttribute('aria-expanded'), glyph: b.textContent.trim() })`, nil)
	if err != nil {
		t.Fatalf("读折叠后按钮: %v", err)
	}
	a0, _ := after.(map[string]interface{})
	if lbl, _ := a0["label"].(string); !strings.Contains(lbl, "展开") {
		t.Fatalf("折叠态 aria-label 应说明「展开侧栏」，实际 %q", lbl)
	}
	if a0["expanded"] != "false" {
		t.Fatalf("折叠态 aria-expanded 应为 false，实际 %v", a0["expanded"])
	}
	if g, _ := a0["glyph"].(string); g != "»" {
		t.Fatalf("折叠态字形应为 »（指向展开），实际 %q", g)
	}
}
