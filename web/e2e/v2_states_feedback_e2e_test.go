// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_states_feedback_e2e_test.go —— 状态反馈三连：巡检播报、切换按钮状态、拖拽投放层语义。
//
// 缺陷背景（2026-12-10 真实浏览器实测）：
//   · 巡检结果是**整块替换**（KPI + 明细），焦点与文档都没变 ⇒ 读屏用户不知道跑完了；
//     按钮也没有 `aria-busy`（大卷要跑几分钟）；
//   · 主题切换按钮没有 `aria-pressed`（密度有）⇒ 同一对切换按钮两种语义；
//   · 拖拽投放层 `#v2-drop-zone` HTML 里写死 `aria-hidden="true"`，打开时也不改 ⇒
//     视觉上显示「松开即上传 / 上传到 X」，读屏却完全读不到。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_VerifyRunAnnouncesAndMarksBusy(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	report := `{"total":3,"ok":2,"mismatched":["a.bin"],"missing":[],"errors":[],"skipped":1}`
	if err := page.Route("**/api/verify", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(report),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route verify: %v", err)
	}
	if _, err := page.Goto(baseURL + "/ui/v2/#/system/verify"); err != nil {
		t.Fatalf("打开巡检: %v", err)
	}
	if err := waitLoc(page, "#v2-vf-run", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("巡检按钮未渲染: %v", err)
	}
	if err := page.Locator("#v2-vf-run").Click(); err != nil {
		t.Fatalf("开始巡检: %v", err)
	}
	// ① 播报：结果整块替换后必须向读屏说明「跑完了 + 计数」。
	if werr := waitEval(page, `() => {
		const l = document.getElementById('v2-live');
		const t = l ? (l.textContent || '') : '';
		return t.indexOf('巡检完成') >= 0 && t.indexOf('3') >= 0 && t.indexOf('不符 1') >= 0;
	}`); werr != nil {
		got, _ := page.Evaluate(`() => (document.getElementById('v2-live') || {}).textContent`, nil)
		t.Fatalf("巡检完成应播报计数（实际 %v）: %v", got, werr)
	}
	// ② 结束后按钮复位（busy 清掉、文案还原、可再次运行）。
	if werr := waitEval(page, `() => {
		const b = document.getElementById('v2-vf-run');
		return !b.disabled && b.textContent.trim() === '开始巡检' && !b.getAttribute('aria-busy');
	}`); werr != nil {
		m, _ := page.Evaluate(`() => { const b = document.getElementById('v2-vf-run'); return { d: b.disabled, t: b.textContent.trim() }; }`, nil)
		t.Fatalf("巡检结束按钮应复位（实际 %v）: %v", m, werr)
	}
}

func TestV2_TogglesExposePressedStateAndDropZoneAria(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"files":[{"name":"a.txt","size":1,"is_dir":false,"mod_time":1700000000,"checksum":"c1","volume":"default"}],"total":1}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	// 投放层只在**具体卷**下允许（「全部卷」是多卷聚合视图，上传目标不可预期）⇒ 显式给一个卷，
	// 否则 `canUploadTo('')` 为 false、拖入时投放层根本不出现（此前靠环境里的卷，批次里会红）。
	if err := page.Route("**/api/volumes", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusOK),
			Body:    playwright.String(`{"volumes":[{"name":"default","type":"local","mode":"deny"}]}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route volumes: %v", err)
	}
	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("打开文件页: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("列表未渲染: %v", err)
	}
	// 选中具体卷（等下拉出现该选项）。
	if werr := waitEval(page, `() => {
		const s = document.getElementById('v2-volume');
		if (!s) { return false; }
		const opt = [...s.options].find((o) => o.value === 'default');
		if (!opt) { return false; }
		if (s.value !== 'default') { s.value = 'default'; s.dispatchEvent(new Event('change', { bubbles: true })); }
		return true;
	}`); werr != nil {
		t.Fatalf("卷下拉未就绪: %v", werr)
	}

	// ① 主题/密度：都有 aria-pressed，且切换后翻转 + label 跟着变。
	get := func() (string, string, string, string, error) {
		v, err := page.Evaluate(`() => {
			const t = document.getElementById('v2-theme-toggle');
			const d = document.getElementById('v2-density-toggle');
			return [t.getAttribute('aria-pressed'), t.getAttribute('aria-label'),
				d.getAttribute('aria-pressed'), d.getAttribute('aria-label')].join('|');
		}`, nil)
		if err != nil {
			return "", "", "", "", err
		}
		parts := strings.Split(v.(string), "|")
		return parts[0], parts[1], parts[2], parts[3], nil
	}
	tp0, tl0, dp0, dl0, err := get()
	if err != nil {
		t.Fatalf("读切换按钮: %v", err)
	}
	if tp0 == "" || dp0 == "" {
		t.Fatalf("两个切换按钮都必须有 aria-pressed（theme=%q density=%q）", tp0, dp0)
	}
	if err := page.Locator("#v2-theme-toggle").Click(); err != nil {
		t.Fatalf("点主题: %v", err)
	}
	if err := page.Locator("#v2-density-toggle").Click(); err != nil {
		t.Fatalf("点密度: %v", err)
	}
	if werr := waitEval(page, `() => {
		const t = document.getElementById('v2-theme-toggle');
		const d = document.getElementById('v2-density-toggle');
		return t.getAttribute('aria-pressed') !== '`+tp0+`' &&
			d.getAttribute('aria-pressed') !== '`+dp0+`' &&
			t.getAttribute('aria-label') !== '`+tl0+`' &&
			d.getAttribute('aria-label') !== '`+dl0+`';
	}`); werr != nil {
		t.Fatalf("切换后 pressed/label 都应翻转: %v", werr)
	}

	// ② 拖拽投放层：显示时 aria-hidden 必须为 false（读屏要能读到「松开即上传」）。
	if _, err := page.Evaluate(`() => {
		const dt = new DataTransfer();
		dt.items.add(new File([new Uint8Array(16)], 'x.bin', { type: 'application/octet-stream' }));
		document.dispatchEvent(new DragEvent('dragenter', { bubbles: true, dataTransfer: dt }));
		return true;
	}`, nil); err != nil {
		t.Fatalf("模拟拖入: %v", err)
	}
	if werr := waitEval(page, `() => {
		const z = document.getElementById('v2-drop-zone');
		return !!z && !z.hidden && z.getAttribute('aria-hidden') === 'false' &&
			(z.textContent || '').indexOf('松开即上传') >= 0;
	}`); werr != nil {
		m, _ := page.Evaluate(`() => { const z = document.getElementById('v2-drop-zone'); return { hidden: z.hidden, aria: z.getAttribute('aria-hidden') }; }`, nil)
		t.Fatalf("投放层显示时必须 aria-hidden=false（实际 %v）: %v", m, werr)
	}
	if _, err := page.Evaluate(`() => {
		const dt = new DataTransfer();
		dt.items.add(new File([new Uint8Array(16)], 'x.bin', { type: 'application/octet-stream' }));
		document.dispatchEvent(new DragEvent('dragleave', { bubbles: true, dataTransfer: dt }));
		return true;
	}`, nil); err != nil {
		t.Fatalf("模拟拖出: %v", err)
	}
	if werr := waitEval(page, `() => {
		const z = document.getElementById('v2-drop-zone');
		return !!z && z.hidden && z.getAttribute('aria-hidden') === 'true';
	}`); werr != nil {
		t.Fatalf("拖出后投放层应收起并 aria-hidden=true: %v", werr)
	}
}
