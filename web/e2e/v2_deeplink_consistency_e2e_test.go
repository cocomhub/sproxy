// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_deeplink_consistency_e2e_test.go —— 深链（URL）与界面一致、筛选可分享、禁用态自解释
// （2026-12-12 浏览器实测）。
//
// 缺陷：
//  1. `#/console/cache`（system 域的分区）静默回落控制台概览 —— 界面与 URL 不一致；
//  2. 审计筛选只存内存，刷新/分享即丢（文件搜索与传输筛选早已进 URL）；
//  3. 分页箭头禁用时没有 title（不知是「到边界」还是「加载中」）。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func stubMinimalV2(t *testing.T, page playwright.Page) {
	t.Helper()
	routes := map[string]string{
		"**/api/files?*":      `{"files":[],"total":0,"subdir":"","volume":"main"}`,
		"**/api/volumes":      `{"volumes":[{"name":"main","type":"local","ok":true}],"total":1}`,
		"**/api/volumes/user": `{"volumes":[{"name":"main","type":"local","ok":true}]}`,
		"**/api/ui/prefs":     `{"prefs":{}}`,
		"**/api/config":       `{"log_level":"info","log_format":"","max_upload_bytes":1073741824}`,
		"**/api/cache/pools":  `{"pools":[]}`,
	}
	for pat, body := range routes {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}
}

func TestV2_CrossDomainSectionRedirectsURL(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	stubMinimalV2(t, page)

	for _, tc := range []struct{ from, want, pane string }{
		{"#/console/cache", "#/system/cache", "cache"},
		{"#/console/config", "#/system/config", "config"},
		{"#/console/verify", "#/system/verify", "verify"},
	} {
		if _, err := page.Goto(baseURL + "/ui/v2/" + tc.from); err != nil {
			t.Fatalf("打开 %s: %v", tc.from, err)
		}
		// 期望值内联进脚本（e2e 的 waitEval 不传参）。
		js := `() => {
			const shown = Array.from(document.querySelectorAll('.panel[data-panel] [data-cspane]'))
				.filter((p) => !p.hidden && p.getClientRects().length > 0)
				.map((p) => p.getAttribute('data-cspane'));
			return location.hash === '` + tc.want + `' && shown.indexOf('` + tc.pane + `') >= 0;
		}`
		if werr := waitEval(page, js); werr != nil {
			m, _ := page.Evaluate(`() => ({ hash: location.hash,
				shown: Array.from(document.querySelectorAll('.panel[data-panel] [data-cspane]'))
					.filter((p) => !p.hidden && p.getClientRects().length > 0).map((p) => p.getAttribute('data-cspane')) })`, nil)
			t.Fatalf("%s 必须纠正为 %s 并渲染 %s 分区（实际 %v）: %v", tc.from, tc.want, tc.pane, m, werr)
		}
	}
}

func TestV2_AuditFiltersRoundTripThroughURL(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	stubMinimalV2(t, page)
	if err := page.Route("**/api/audit?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"entries":[],"total":0}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route audit: %v", err)
	}
	if err := page.Route("**/api/audit", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"entries":[],"total":0}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route audit(base): %v", err)
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/system/audit"); err != nil {
		t.Fatalf("打开审计: %v", err)
	}
	if err := waitLoc(page, "#v2-au-apply", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("审计分区未渲染: %v", err)
	}
	// 改筛选 → 查询 ⇒ URL 必须带上（刷新/分享都还过滤得住）。
	if _, err := page.Evaluate(`() => {
		document.getElementById('v2-au-limit').value = '200';
		document.getElementById('v2-au-action').value = 'upload';
		document.getElementById('v2-au-apply').click();
		return true;
	}`, nil); err != nil {
		t.Fatalf("应用筛选: %v", err)
	}
	if werr := waitEval(page, `() => location.hash.indexOf('action=upload') >= 0 && location.hash.indexOf('limit=200') >= 0`); werr != nil {
		m, _ := page.Evaluate(`() => location.hash`, nil)
		t.Fatalf("审计筛选必须进 URL（实际 %v）: %v", m, werr)
	}
	// 直接深链进入 ⇒ 表单必须回填。
	if _, err := page.Goto(baseURL + "/ui/v2/#/system/audit?action=login&limit=500"); err != nil {
		t.Fatalf("深链进入: %v", err)
	}
	if werr := waitEval(page, `() => {
		const a = document.getElementById('v2-au-action');
		const l = document.getElementById('v2-au-limit');
		return !!a && !!l && a.value === 'login' && l.value === '500';
	}`); werr != nil {
		m, _ := page.Evaluate(`() => ({ a: (document.getElementById('v2-au-action') || {}).value,
			l: (document.getElementById('v2-au-limit') || {}).value })`, nil)
		t.Fatalf("深链筛选必须回填表单（实际 %v）: %v", m, werr)
	}
}

func TestV2_PagerDisabledExplainsWhy(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	stubMinimalV2(t, page)
	if err := page.Route("**/api/cloud/tasks?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"tasks":[],"total":0,"page":1}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route tasks: %v", err)
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/transfer"); err != nil {
		t.Fatalf("打开传输页: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-tasks-prev", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("分页器未渲染: %v", err)
	}
	if werr := waitEval(page, `() => {
		const prev = document.getElementById('v2-cs-tasks-prev');
		const next = document.getElementById('v2-cs-tasks-next');
		if (!prev || !next) { return false; }
		const p = prev.disabled ? prev.getAttribute('title') : null;
		const n = next.disabled ? next.getAttribute('title') : null;
		return (!prev.disabled || !!p) && (!next.disabled || !!n);
	}`); werr != nil {
		m, _ := page.Evaluate(`() => ({ prev: { d: document.getElementById('v2-cs-tasks-prev').disabled,
			t: document.getElementById('v2-cs-tasks-prev').getAttribute('title') },
			next: { d: document.getElementById('v2-cs-tasks-next').disabled,
			t: document.getElementById('v2-cs-tasks-next').getAttribute('title') } })`, nil)
		t.Fatalf("禁用的分页箭头必须用 title 说明原因（实际 %v）: %v", m, werr)
	}
}
