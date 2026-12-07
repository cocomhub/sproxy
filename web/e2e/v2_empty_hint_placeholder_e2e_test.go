// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_empty_hint_placeholder_e2e_test.go —— 筛选空态用「命名占位符」渲染精确文案（真实浏览器）。
//
// 背景（2026-12-06 用户裁定）：为绕开 i18n 不支持变量插值而把文案降级成「没有匹配的结果」是技术债；
// 正确解法是给 i18n 加**命名占位符**（整句进词典、变量翻译后回填），中文能写出
// 「没有匹配「abc」的任务」，英文各自语序也正确。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

// TestV2_EmptyHintRendersQueryAndLabel 锁「空态文案含实际搜索词与名词，且无 {{}} 残留」。
func TestV2_EmptyHintRendersQueryAndLabel(t *testing.T) {
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	// 所有列表都返回空 ⇒ 空态出现。
	for _, pat := range []string{"**/api/cloud/tasks*", "**/api/issues*"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"tasks":[],"items":[],"total":0}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user", "**/api/stats", "**/api/audit*", "**/api/cloud/groups*", "**/api/sync/tasks*", "**/api/sync/conflicts*"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"volumes":[],"items":[],"tasks":[],"groups":[],"conflicts":[]}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	cacheE2EOpenConsoleSection(t, page, baseURL, "tasks")
	if err := waitLoc(page, "#v2-cs-tasks-empty", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("空态未出现: %v", err)
	}
	// 输入搜索词 ⇒ 空态应变成「没有匹配「zz」的任务」。
	if err := page.Locator("#v2-cs-tasks-q").Fill("zz"); err != nil {
		t.Fatalf("填搜索: %v", err)
	}
	deadline := 0
	var txt string
	for deadline < 60 {
		raw, _ := page.Evaluate(`() => {
			const e = document.querySelector('#v2-cs-tasks-empty');
			return e ? e.textContent : '';
		}`, nil)
		txt, _ = raw.(string)
		if strings.Contains(txt, "zz") {
			break
		}
		_, _ = page.Evaluate(`() => new Promise(r => requestAnimationFrame(() => setTimeout(r, 50)))`, nil)
		deadline++
	}
	if !strings.Contains(txt, "zz") {
		t.Fatalf("空态应含实际搜索词（命名占位符回填），实际 %q", txt)
	}
	if !strings.Contains(txt, "任务") {
		t.Fatalf("空态应含名词「任务」，实际 %q", txt)
	}
	if strings.Contains(txt, "{{") {
		t.Fatalf("不得残留占位符字面量，实际 %q", txt)
	}
}
