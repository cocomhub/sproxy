// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_checkbox_hit_e2e_test.go —— 复选框命中区契约（WCAG 2.5.8 AA：≥24×24）。
//
// 缺陷背景（2026-12-10 真实浏览器实测）：表格里的裸 15px 复选框（全选 / 每行选择）命中区只有
// 15×15，密集表格里很难点中、触屏几乎点不到。修法是视觉不变、命中区变大（`label.cb-hit` 24×24）。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_CheckboxHitTargetIsAtLeast24px(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	// 桌面尺寸：窄屏（<900）会切成卡片模式并隐藏表头，「全选」本来就不在（另一套布局）。
	if err := page.SetViewportSize(1440, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}

	body := `{"files":[{"name":"a.mp4","size":1,"is_dir":false,"mod_time":1700000000,"checksum":"c1"},
		{"name":"b.mp4","size":2,"is_dir":false,"mod_time":1700000001,"checksum":"c2"}],"total":2}`
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("打开文件页: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("文件行未渲染: %v", err)
	}

	// ① 全选与行内复选框的可点区域都必须 ≥24×24（量的是**命中区**，不是视觉方框）。
	// 首帧可能还没完成布局（实测 rect 为 0×0 的假红）⇒ 先等命中区 >0 再量。
	if _, werr := page.WaitForFunction(`() => {
		const all = document.getElementById('v2-select-all');
		const row = document.querySelector('#v2-file-body .cb');
		const box = (e) => { const r = e.getBoundingClientRect(); return r.width * r.height; };
		const ah = all && all.closest('label.cb-hit');
		const rh = row && row.closest('label.cb-hit');
		return !!(ah && rh && box(ah) > 0 && box(rh) > 0);
	}`, nil, playwright.PageWaitForFunctionOptions{Timeout: e2eTimeout()}); werr != nil {
		t.Fatalf("命中区未渲染: %v", werr)
	}
	got, err := page.Evaluate(`() => {
		const box = (el) => { const r = el.getBoundingClientRect(); return [Math.round(r.width), Math.round(r.height)]; };
		const all = document.getElementById('v2-select-all');
		const row = document.querySelector('#v2-file-body .cb');
		const hitOf = (cb) => (cb && cb.closest('label.cb-hit')) || null;
		const ah = hitOf(all);
		const rh = hitOf(row);
		return {
			allW: ah ? box(ah)[0] : -1, allH: ah ? box(ah)[1] : -1,
			rowW: rh ? box(rh)[0] : -1, rowH: rh ? box(rh)[1] : -1,
			visW: all ? box(all)[0] : -1,
		};
	}`, nil)
	if err != nil {
		t.Fatalf("量命中区: %v", err)
	}
	m, ok := got.(map[string]interface{})
	if !ok {
		t.Fatalf("量命中区: 结果不是对象: %T %v", got, got)
	}
	num := func(k string) float64 {
		switch v := m[k].(type) {
		case float64:
			return v
		case int:
			return float64(v)
		case int64:
			return float64(v)
		default:
			t.Fatalf("字段 %s 类型异常: %T %v（原始结果 %v）", k, m[k], m[k], got)
			return 0
		}
	}
	if w, h := num("allW"), num("allH"); w < 24 || h < 24 {
		t.Fatalf("「全选」命中区 = %vx%v（-1 表示没有 label.cb-hit 包裹），必须 ≥24×24", w, h)
	}
	if w, h := num("rowW"), num("rowH"); w < 24 || h < 24 {
		t.Fatalf("行内复选框命中区 = %vx%v（-1 表示没有 label.cb-hit 包裹），必须 ≥24×24", w, h)
	}
	// 视觉尺寸仍是 15px（表格密度不变）。
	if w := num("visW"); w > 16 {
		t.Fatalf("复选框视觉宽度 = %v，应保持 15px（只放大命中区）", w)
	}

	// ② 点命中区的**边缘**（不是复选框本身）也要能勾选 —— 这才是命中区变大的实际收益。
	hit := page.Locator("label.cb-hit").Nth(1)
	if err := hit.Click(playwright.LocatorClickOptions{Position: &playwright.Position{X: 2, Y: 2}}); err != nil {
		t.Fatalf("点击命中区边缘: %v", err)
	}
	if err := waitForChecked(page, "#v2-file-body tr", true); err != nil {
		t.Fatalf("点命中区边缘应勾选该行: %v", err)
	}
}

// waitForChecked 轮询第一行的复选框是否达到期望的勾选状态。
func waitForChecked(page playwright.Page, rowSel string, want bool) error {
	expr := `() => { const cb = document.querySelector('#v2-file-body .cb'); return !!(cb && cb.checked) === ` + boolLit(want) + `; }`
	_, err := page.WaitForFunction(expr, nil, playwright.PageWaitForFunctionOptions{Timeout: e2eTimeout()})
	return err
}

func boolLit(v bool) string {
	if v {
		return "true"
	}
	return "false"
}
