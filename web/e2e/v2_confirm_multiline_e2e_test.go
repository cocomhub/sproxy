// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_confirm_multiline_e2e_test.go —— 多行确认文案必须真的**分行显示**。
//
// 缺陷背景（2026-12-07，人工使用体验）：破坏性确认与重命名确认用 `\n` 分段（说明 / 任务、当前名 / 新名），
// 但 `#v2-confirm-msg` 是普通 `<p>`（`white-space: normal`）⇒ 换行被折叠成空格，两段挤成一句，
// 读起来像「将覆盖目标…不可撤销） 任务：a.bin」。

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_ConfirmMessageRendersLineBreaks(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	task := `{"id":"t1","url":"http://example.com/a.bin","filename":"a.bin","status":"failed",` +
		`"volume":"main","updated_at":"2026-01-01T00:00:00Z","total_size":1024,` +
		`"actions":[{"action":"retry_transfer_overwrite","label":"覆盖写入"}]}`
	tasksBody := `{"items":[` + task + `],"tasks":[` + task + `],"total":1,"offset":0,"limit":50}`
	for _, pat := range []string{"**/api/cloud/tasks?*", "**/api/cloud/tasks"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(tasksBody),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user", "**/api/ui/prefs", "**/api/stats", "**/api/sync/tasks", "**/api/sync/conflicts"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"volumes":[],"prefs":{},"stats":{},"items":[],"tasks":[],"total":0}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/#/transfer", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-tf-body tr [data-plan-action=retry_transfer_overwrite]",
		playwright.WaitForSelectorStateVisible, 10000); err != nil {
		t.Fatalf("覆盖写入按钮未渲染: %v", err)
	}
	if err := page.Locator("#v2-tf-body tr [data-plan-action=retry_transfer_overwrite]").First().Click(
		playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点覆盖写入: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm-msg", playwright.WaitForSelectorStateVisible, 6000); err != nil {
		t.Fatalf("确认框未出现: %v", err)
	}
	// ① 计算样式必须是 pre-line（否则 `\n` 被折叠）；
	// ② 视觉上真的多行：高度 > 1.8 × 行高（单行只能 ≈1 行高）。
	v, err := page.Evaluate(`(function(){
		var el = document.getElementById('v2-confirm-msg');
		if (!el) return 'no-el';
		var cs = getComputedStyle(el);
		var lh = parseFloat(cs.lineHeight) || parseFloat(cs.fontSize) * 1.4;
		var h = el.getBoundingClientRect().height;
		return cs.whiteSpace + '|' + (h / lh).toFixed(2);
	})()`)
	if err != nil {
		t.Fatalf("读数: %v", err)
	}
	got, _ := v.(string)
	if got == "no-el" {
		t.Fatalf("确认文案元素不存在")
	}
	if len(got) < 8 || got[:8] != "pre-line" {
		t.Fatalf("#v2-confirm-msg 必须 white-space: pre-line（实际 %q）", got)
	}
	// 行数比：h/lh ≥ 2 说明至少两行（文案是 3 段：说明 / 空行 / 任务）。
	var ratio float64
	if _, err := fmt.Sscanf(got[9:], "%f", &ratio); err != nil {
		t.Fatalf("解析行数比 %q: %v", got, err)
	}
	if ratio < 1.8 {
		t.Fatalf("确认文案应分行显示（高度/行高 = %.2f，单行应 ≈1）", ratio)
	}
}
