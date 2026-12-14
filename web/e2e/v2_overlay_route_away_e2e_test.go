// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_overlay_route_away_e2e_test.go —— 单例浮层跟着路由关闭 + 带输入确认框回车能提交。
// 2026-12-13 实测：设置面板/命令面板/确认框切路由后留在新页面；confirm.js 回车抛 ReferenceError。

import (
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_OverlaysCloseOnRouteAway(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)

	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("打开文件页: %v", err)
	}
	if err := waitLoc(page, "#v2-settings-open", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("设置入口未渲染: %v", err)
	}
	// ① 设置面板：切路由后必须关闭
	if err := page.Locator("#v2-settings-open").Click(); err != nil {
		t.Fatalf("打开设置: %v", err)
	}
	if err := waitEval(page, `() => document.getElementById('v2-settings').hidden === false`); err != nil {
		t.Fatalf("设置应打开: %v", err)
	}
	if _, err := page.Evaluate(`() => { location.hash = '#/trash'; return true; }`, nil); err != nil {
		t.Fatalf("切路由: %v", err)
	}
	if err := waitEval(page, `() => document.getElementById('v2-settings').hidden === true`); err != nil {
		t.Fatalf("切路由后设置面板应关闭（此前会留在新页面上）: %v", err)
	}
	// ② 命令面板：同上
	if _, err := page.Evaluate(`() => { location.hash = '#/files'; return true; }`, nil); err != nil {
		t.Fatalf("回到文件页: %v", err)
	}
	if err := page.Locator("#v2-cmdk-open").Click(); err != nil {
		t.Fatalf("打开命令面板: %v", err)
	}
	if err := waitEval(page, `() => document.getElementById('v2-cmdk').hidden === false`); err != nil {
		t.Fatalf("命令面板应打开: %v", err)
	}
	if _, err := page.Evaluate(`() => { location.hash = '#/trash'; return true; }`, nil); err != nil {
		t.Fatalf("切路由: %v", err)
	}
	if err := waitEval(page, `() => document.getElementById('v2-cmdk').hidden === true`); err != nil {
		t.Fatalf("切路由后命令面板应关闭: %v", err)
	}
	// ③ 带输入的确认框：回车必须提交（confirm.js 的 d.activeElement 曾抛 ReferenceError）
	if _, err := page.Evaluate(`() => { location.hash = '#/files'; return true; }`, nil); err != nil {
		t.Fatalf("回到文件页: %v", err)
	}
	if _, err := page.Evaluate(`() => {
		window.__got = null;
		window.v2confirm.open({ title: '测试', message: 'm', label: '名称', okText: '创建', mode: 'input' },
			function (v) { window.__got = v; });
		return true;
	}`, nil); err != nil {
		t.Fatalf("打开输入确认框: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm-input", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("确认框输入框未出现: %v", err)
	}
	if err := page.Locator("#v2-confirm-input").Fill("abc"); err != nil {
		t.Fatalf("填写输入: %v", err)
	}
	if err := page.Locator("#v2-confirm-input").Press("Enter"); err != nil {
		t.Fatalf("回车: %v", err)
	}
	if err := waitEval(page, `() => window.__got === 'abc'`); err != nil {
		v, _ := page.Evaluate(`() => window.__got`, nil)
		t.Fatalf("带输入确认框回车应提交（实际 %v）: %v", v, err)
	}
}
