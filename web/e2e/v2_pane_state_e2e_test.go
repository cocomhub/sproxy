// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_pane_state_e2e_test.go —— 两条「信息完整」回归（2026-12-11 真实浏览器实测）：
//
//  1. 配置分区：编辑字段后必须**立刻**显示「未保存的改动」（此前只有刷新被阻断时才冒横幅，
//     用户改完不知道存没存）；「重新载入」后清除。
//  2. Hub 分区：读取失败/未启用时**只留横幅**，不得再显示「没有已注册节点」空态
//     （两处说同一件事，且「没有节点」是编造的结论；未启用要给可执行出路）。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_ConfigPaneShowsUnsavedBadge(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	cfg := `{"logging":{"level":"info"},"server":{"max_upload_bytes":"1GiB"}}`
	if err := page.Route("**/api/config", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(cfg),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route config: %v", err)
	}
	stubV2Shell(t, page)

	if _, err := page.Goto(baseURL + "/ui/v2/#/system/config"); err != nil {
		t.Fatalf("打开配置分区: %v", err)
	}
	if err := waitLoc(page, "#v2-cfg-dirty", playwright.WaitForSelectorStateHidden, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("首帧「未保存」标记应隐藏: %v", err)
	}

	// ① 编辑一个字段 ⇒ 标记立刻可见 + data-dirty=1。
	if _, err := page.Evaluate(`() => {
		const input = [...document.querySelectorAll('[data-cspane="config"] input')].find((n) => n.getClientRects().length);
		if (!input) { return false; }
		input.dispatchEvent(new Event('input', { bubbles: true }));
		return true;
	}`, nil); err != nil {
		t.Fatalf("模拟编辑: %v", err)
	}
	if werr := waitEval(page, `() => {
		const badge = document.getElementById('v2-cfg-dirty');
		const pane = document.querySelector('[data-cspane="config"]');
		return badge && !badge.hidden && badge.getClientRects().length > 0 &&
			pane.getAttribute('data-dirty') === '1' && badge.textContent.trim() === '未保存的改动';
	}`); werr != nil {
		m, _ := page.Evaluate(`() => { const b = document.getElementById('v2-cfg-dirty'); const p = document.querySelector('[data-cspane="config"]'); return { hidden: b.hidden, dirty: p.getAttribute('data-dirty'), txt: b.textContent.trim() }; }`, nil)
		t.Fatalf("编辑后应显示「未保存的改动」（实际 %v）: %v", m, werr)
	}

	// ② 「重新载入」⇒ 标记消失 + data-dirty=0。
	if err := page.Locator("#v2-cfg-reset").Click(); err != nil {
		t.Fatalf("点重新载入: %v", err)
	}
	if werr := waitEval(page, `() => {
		const badge = document.getElementById('v2-cfg-dirty');
		const pane = document.querySelector('[data-cspane="config"]');
		return badge.hidden && pane.getAttribute('data-dirty') === '0';
	}`); werr != nil {
		m, _ := page.Evaluate(`() => { const b = document.getElementById('v2-cfg-dirty'); const p = document.querySelector('[data-cspane="config"]'); return { hidden: b.hidden, dirty: p.getAttribute('data-dirty') }; }`, nil)
		t.Fatalf("重新载入后标记应清除（实际 %v）: %v", m, werr)
	}
}

func TestV2_HubNotEnabledShowsOnlyBanner(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	// Hub 未启用：/api/hub/nodes 返回 501。
	for _, pat := range []string{"**/api/hub/nodes", "**/api/hub/stats"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusNotImplemented), Body: playwright.String(`{"error":"hub disabled"}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/system/hub"); err != nil {
		t.Fatalf("打开 Hub 分区: %v", err)
	}
	if werr := waitEval(page, `() => {
		const state = document.getElementById('v2-hub-state');
		const empty = document.getElementById('v2-hub-empty');
		const stats = document.getElementById('v2-hub-stats');
		if (!state || state.hidden) { return false; }
		const txt = (state.textContent || '').trim();
		return txt.indexOf('Hub 未启用') >= 0 && txt.indexOf('hub.enabled') >= 0 &&
			!!empty && empty.hidden && !!stats && stats.hidden;
	}`); werr != nil {
		m, _ := page.Evaluate(`() => {
			const s = document.getElementById('v2-hub-state');
			const e = document.getElementById('v2-hub-empty');
			const st = document.getElementById('v2-hub-stats');
			return { state: s && !s.hidden ? s.textContent.trim().slice(0, 60) : null, emptyHidden: e && e.hidden, statsHidden: st && st.hidden };
		}`, nil)
		t.Fatalf("未启用时只应留横幅（含 hub.enabled 出路），空态/统计必须隐藏（实际 %v）: %v", m, werr)
	}
}
