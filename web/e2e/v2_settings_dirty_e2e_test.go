// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_settings_dirty_e2e_test.go —— 设置面板的保存按钮必须「有改动才启用」，
// 且保存成功后回到禁用（2026-12-13 实测：此前恒可点 ⇒ 点一下也提交 + 「已保存」虚假反馈）。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_SettingsSaveEnabledOnlyWhenDirty(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)

	// GET /api/ui/prefs 恒返回空偏好（回填值），PUT 计次。
	puts := 0
	if err := page.Route("**/api/ui/prefs", func(route playwright.Route) {
		if route.Request().Method() == http.MethodPut {
			puts++
		}
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"prefs":{}}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route prefs: %v", err)
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/system/config"); err != nil {
		t.Fatalf("打开系统配置: %v", err)
	}
	if err := waitLoc(page, "#v2-settings-open", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("设置入口未渲染: %v", err)
	}
	if err := page.Locator("#v2-settings-open").Click(); err != nil {
		t.Fatalf("打开设置: %v", err)
	}
	if err := waitLoc(page, "#v2-set-delete-save", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("保存按钮未渲染: %v", err)
	}
	// ① 未改动 ⇒ 禁用 + title 自解释
	if err := waitEval(page, `() => {
		const b = document.getElementById('v2-set-delete-save');
		return !!b && b.disabled === true && (b.title || '').indexOf('没有需要保存的修改') >= 0;
	}`); err != nil {
		v, _ := page.Evaluate(`() => { const b = document.getElementById('v2-set-delete-save'); return {d: b && b.disabled, t: b && b.title}; }`, nil)
		t.Fatalf("未改动时保存应禁用且能自解释（实际 %v）: %v", v, err)
	}
	// ② 改动 ⇒ 启用（用**真实键盘 Space**：复选框的键盘路径必须与鼠标一致）
	if err := page.Locator("#v2-set-skip-confirm").Press("Space"); err != nil {
		t.Fatalf("键盘切换跳过确认: %v", err)
	}
	if err := waitEval(page, `() => document.getElementById('v2-set-delete-save').disabled === false`); err != nil {
		t.Fatalf("改动后保存应启用: %v", err)
	}
	// ②b 改回原值 ⇒ 视为无改动（判据是「值是否偏离基线」，不是「碰过控件」）
	if err := page.Locator("#v2-set-skip-confirm").Click(); err != nil {
		t.Fatalf("切回原值: %v", err)
	}
	if err := waitEval(page, `() => document.getElementById('v2-set-delete-save').disabled === true`); err != nil {
		t.Fatalf("切回原值后应视为无改动（实际仍启用?）: %v", err)
	}
	// ③ 再改动后保存 ⇒ 回到禁用（inflightGuard 的 restore 不得把按钮写回可点）
	if err := page.Locator("#v2-set-skip-confirm").Click(); err != nil {
		t.Fatalf("再次切换: %v", err)
	}
	if err := waitEval(page, `() => document.getElementById('v2-set-delete-save').disabled === false`); err != nil {
		t.Fatalf("再次改动后应启用: %v", err)
	}
	if err := page.Locator("#v2-set-delete-save").Click(); err != nil {
		t.Fatalf("点保存: %v", err)
	}
	// 先等「已保存」toast —— 否则在途中按钮本来就 disabled（guard 设的），
	// 立刻断言 disabled===true 会**假绿**（变异验证实测：去掉 afterRestore 也通过）。
	if err := waitEval(page, `() => {
		const t = document.getElementById('v2-toasts');
		return !!t && (t.textContent || '').indexOf('删除默认方式已保存') >= 0;
	}`); err != nil {
		t.Fatalf("等保存完成: %v", err)
	}
	if err := waitEval(page, `() => document.getElementById('v2-set-delete-save').disabled === true`); err != nil {
		t.Fatalf("保存成功后保存按钮应回到禁用（restore 覆盖了 dirty 契约?）: %v", err)
	}
	if puts != 1 {
		t.Fatalf("应只提交 1 次 PUT，实际 %d", puts)
	}
}
