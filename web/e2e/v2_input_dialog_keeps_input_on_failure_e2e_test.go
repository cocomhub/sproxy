// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_input_dialog_keeps_input_on_failure_e2e_test.go —— 重命名失败时输入保留、原因显示在框内。
//
// 缺陷背景（2026-12-07，人工使用体验）：`submitDialog` 先 `closeDialog()` 再执行动作 ⇒
// 失败（如「目标已存在」）时框已关、用户输入丢了，只能看到角落 toast 再重新打开重打一遍。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_RenameFailureKeepsDialogAndInput(t *testing.T) {
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	body := `{"files":[{"name":"a.mp4","size":1,"is_dir":false,"mod_time":1700000000,"checksum":"c1"}],"total":1}`
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	// 重命名**失败**（目标已有同名文件）—— 真实服务端返回 409 + 中文原因。
	if err := page.Route("**/rename?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusConflict),
			Body:    playwright.String(`{"error":"目标路径已存在"}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route rename: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"volumes":[{"name":"demo","type":"local","state":"healthy"}]}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := page.Locator(".nav[data-route=files]").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("进入文件页: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("文件行未渲染: %v", err)
	}
	if err := page.Locator("#v2-file-body tr").First().Locator("button[data-action=rename]").Click(
		playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点重命名: %v", err)
	}
	if err := waitLoc(page, "#v2-dlg-input", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("输入框未出现: %v", err)
	}
	if err := page.Locator("#v2-dlg-input").Fill("dup.mp4"); err != nil {
		t.Fatalf("填名: %v", err)
	}
	if err := page.Locator("[data-dlg=ok]").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("确定: %v", err)
	}
	// 失败后：框仍在、输入保留、错误显示在框内。
	if err := waitLoc(page, "#v2-dlg-err", playwright.WaitForSelectorStateVisible, 6000); err != nil {
		t.Fatalf("失败原因应显示在框内: %v", err)
	}
	raw, _ := page.Evaluate(`() => {
		const wrap = document.querySelector('#v2-dlg-input').closest('.modal-backdrop');
		const input = document.querySelector('#v2-dlg-input');
		const err = document.querySelector('#v2-dlg-err');
		const ok = document.querySelector('[data-dlg=ok]');
		return {
			open: wrap ? !wrap.hidden : false,
			value: input ? input.value : '',
			errText: err ? err.textContent : '',
			okDisabled: ok ? ok.disabled : true
		};
	}`, nil)
	m, _ := raw.(map[string]any)
	if open, _ := m["open"].(bool); !open {
		t.Fatal("失败后对话框不应关闭（否则用户输入丢失、要从头重打）")
	}
	if v, _ := m["value"].(string); v != "dup.mp4" {
		t.Fatalf("输入应保留，实际 %q", v)
	}
	if txt, _ := m["errText"].(string); !strings.Contains(txt, "已存在") {
		t.Fatalf("框内应显示失败原因，实际 %q", txt)
	}
	if d, _ := m["okDisabled"].(bool); d {
		t.Fatal("失败后「确定」应恢复可用（允许改名重试）")
	}
	if err := page.Locator("[data-dlg=cancel]").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("取消: %v", err)
	}
}
