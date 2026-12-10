// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_palette_sections_e2e_test.go —— 命令面板的分区项必须来自 DOM（域名正确、不漂移）。
//
// 缺陷背景（2026-12-10 真实浏览器实测）：命令表是手写的 —— 所有分区都标成「控制台 · X」，
// 但 volumes/cache/verify/audit/access/config/notify 早已在「系统」域；表里还留着已迁走的
// 「云端任务」（现在在传输页），并缺了分享链接、Mesh、Hub 等。搜「巡检」看到
// 「控制台 · 巡检」，跳过去却是「系统 / 巡检」。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_CommandPaletteSectionsFollowDomains(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	for _, pat := range []string{"**/api/volumes*", "**/api/secrets*", "**/api/cache/pools*", "**/api/shares*"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"volumes":[],"secrets":[],"pools":[],"entries":[],"shares":[],"total":0}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}
	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("打开文件页: %v", err)
	}
	if err := page.Locator("#v2-search").WaitFor(playwright.LocatorWaitForOptions{
		State: playwright.WaitForSelectorStateVisible, Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("页面未就绪: %v", err)
	}
	if err := page.Keyboard().Press("Control+k"); err != nil {
		t.Fatalf("打开命令面板: %v", err)
	}
	if err := waitLoc(page, "#v2-cmdk-input", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("命令面板未打开: %v", err)
	}

	// ① 分区项必须与左栏一致：控制台域 3 项、系统域 9 项（名字取自左栏渲染文本）。
	got, err := page.Evaluate(`() => {
		const labels = [...document.querySelectorAll('#v2-cmdk-list [role=option]')].map((o) => o.textContent.trim());
		const sections = labels.filter((t) => t.indexOf(' · ') >= 0);
		const sysNav = [...document.querySelectorAll('#v2-sys-nav [data-cs]')].map((b) => ({
			cs: b.getAttribute('data-cs'),
			txt: ((b.querySelector('.rail-txt') || b).textContent || '').trim(),
		}));
		const csNav = [...document.querySelectorAll('#v2-cs-nav [data-cs]')].map((b) => ({
			cs: b.getAttribute('data-cs'),
			txt: ((b.querySelector('.rail-txt') || b).textContent || '').trim(),
		}));
		return { labels, sections, sysNav, csNav };
	}`, nil)
	if err != nil {
		t.Fatalf("读命令面板: %v", err)
	}
	m, _ := got.(map[string]interface{})
	sections, _ := m["sections"].([]interface{})
	csNav, _ := m["csNav"].([]interface{})
	sysNav, _ := m["sysNav"].([]interface{})
	if len(sections) != len(csNav)+len(sysNav) {
		t.Fatalf("分区命令数 = %d，左栏合计 = %d（命令表必须来自 DOM）", len(sections), len(csNav)+len(sysNav))
	}
	for _, raw := range sysNav {
		it, _ := raw.(map[string]interface{})
		want := "系统 · " + it["txt"].(string)
		found := false
		for _, s := range sections {
			if s == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("系统域分区缺少命令项 %q（当前：%v）", want, sections)
		}
	}

	// ② 搜「巡检」⇒ 命中的是「系统 · 巡检」，选中后真的到 #/system/verify。
	if err := page.Locator("#v2-cmdk-input").Fill("巡检"); err != nil {
		t.Fatalf("输入搜索: %v", err)
	}
	if werr := waitEval(page, `() => {
		const opts = [...document.querySelectorAll('#v2-cmdk-list [role=option]')];
		return opts.length >= 1 && opts[0].textContent.trim().indexOf('系统 · ') === 0;
	}`); werr != nil {
		first, _ := page.Evaluate(`() => { const o = document.querySelector('#v2-cmdk-list [role=option]'); return o ? o.textContent.trim() : ''; }`, nil)
		t.Fatalf("搜「巡检」应命中「系统 · 巡检」（实际 %v）: %v", first, werr)
	}
	if err := page.Keyboard().Press("Enter"); err != nil {
		t.Fatalf("回车执行: %v", err)
	}
	if werr := waitEval(page, `() => location.hash === '#/system/verify'`); werr != nil {
		h, _ := page.Evaluate(`() => location.hash`, nil)
		t.Fatalf("执行后应到 #/system/verify（实际 %v）: %v", h, werr)
	}
	sub, _ := page.Locator("#v2-subtitle").TextContent()
	if !strings.Contains(sub, "/") || !strings.Contains(sub, "巡检") {
		t.Fatalf("副标题应显示「系统 / 巡检」，实际 %q", sub)
	}
	// ③ 已迁走的分区不得再出现在面板里（云端任务现在只在传输页）。
	if bad, _ := page.Evaluate(`() => [...document.querySelectorAll('#v2-cmdk-list [role=option]')]
		.some((o) => o.textContent.indexOf('云端任务') >= 0)`, nil); bad == true {
		t.Fatalf("命令面板不应再有「云端任务」（已迁到传输页）")
	}
}
