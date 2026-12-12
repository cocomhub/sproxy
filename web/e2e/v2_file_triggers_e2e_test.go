// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_file_triggers_e2e_test.go —— 文件选择类入口的键盘可达性（2026-12-13 逐路由 Tab 实测）。
//
// 缺陷：上传与「导入 TSV」都是 `<label for>` + hidden file input ⇒ 两者都不在 Tab 序列，
// 键盘用户完全无法上传/导入（文件页与传输页的核心动作）。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_UploadTriggerIsKeyboardReachable(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	// 文件列表走真实服务端 + 显式给一个卷（stubV2Shell 的空卷列表会让上传闸门关闭）。
	if err := page.Route("**/api/files?*", func(route playwright.Route) { _ = route.Continue() }); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"volumes":[{"name":"default","type":"local","ok":true}],"total":1}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}
	if err := page.AddInitScript(playwright.Script{Content: playwright.String(`() => {
		try { localStorage.setItem('sproxy_v2_volume', 'default'); } catch (e) {}
	}`)}); err != nil {
		t.Fatalf("AddInitScript: %v", err)
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("打开文件页: %v", err)
	}
	// 等视图初始化（卷下拉有值）后再断言。
	if werr := waitEval(page, `() => {
		const v = document.getElementById('v2-volume');
		return !!v && v.options.length > 0 && v.value !== '';
	}`); werr != nil {
		t.Fatalf("文件视图未初始化: %v", werr)
	}
	// ① 触发器必须可聚焦（Tab 能到）② 点击必须触发原生文件选择器（input.click）。
	if err := page.Locator("#v2-upload-open").Focus(); err != nil {
		t.Fatalf("上传触发器不可聚焦（仍是 label？）: %v", err)
	}
	if werr := waitEval(page, `() => document.activeElement && document.activeElement.id === 'v2-upload-open'`); werr != nil {
		t.Fatalf("焦点未落在上传触发器: %v", werr)
	}
	if _, err := page.Evaluate(`() => {
		const input = document.getElementById('v2-upload-input');
		window.__uploadClicks = 0;
		const orig = input.click.bind(input);
		input.click = function () { window.__uploadClicks += 1; };
		document.getElementById('v2-upload-open').click();
		input.click = orig;
		return true;
	}`, nil); err != nil {
		t.Fatalf("点击上传触发器: %v", err)
	}
	if v, err := page.Evaluate(`() => window.__uploadClicks`, nil); err != nil || toInt(v) < 1 {
		t.Fatalf("点击上传触发器必须打开文件选择器（实际 %v, err=%v）", v, err)
	}
}

func TestV2_ImportTriggerIsKeyboardReachable(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)

	if _, err := page.Goto(baseURL + "/ui/v2/#/transfer"); err != nil {
		t.Fatalf("打开传输页: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-tasks-import-open", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("导入 TSV 触发器不可见: %v", err)
	}
	if err := page.Locator("#v2-cs-tasks-import-open").Focus(); err != nil {
		t.Fatalf("导入触发器不可聚焦（仍是 label？）: %v", err)
	}
	if _, err := page.Evaluate(`() => {
		const input = document.getElementById('v2-cs-tasks-import');
		window.__importClicks = 0;
		const orig = input.click.bind(input);
		input.click = function () { window.__importClicks += 1; };
		document.getElementById('v2-cs-tasks-import-open').click();
		input.click = orig;
		return true;
	}`, nil); err != nil {
		t.Fatalf("点击导入触发器: %v", err)
	}
	if v, err := page.Evaluate(`() => window.__importClicks`, nil); err != nil || toInt(v) < 1 {
		t.Fatalf("点击导入触发器必须打开文件选择器（实际 %v, err=%v）", v, err)
	}
}

// toInt 把 Playwright 返回的数值（int / float64 / nil）归一成 int。
func toInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return 0
	}
}
