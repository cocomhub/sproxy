// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_loading_states_e2e_test.go —— 列表「加载中…」占位的回归锁定（2026-12-11 实测）。
//
// 缺陷：表格首帧纯空白（tbody 空 + 空态 hidden）⇒ 用户以为「没有数据」；先渲染空态又会闪
// 「暂无…」。修法：统一 `v2dom.loadingState`（没有行时放占位并隐藏空态），失败分支 render([])
// 清掉占位。
//
// 用例：把一个接口的响应**挂住**（channel），断言占位行出现且空态隐藏；放行后占位消失、
// 真实空态/数据出现。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_ListShowsLoadingPlaceholder(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)

	cases := []struct {
		name    string
		route   string
		hash    string
		tbody   string
		emptyID string
		body    string
	}{
		{name: "shares", route: "**/api/shares", hash: "/ui/v2/#/console/shares", tbody: "v2-sh-body", emptyID: "v2-sh-empty", body: `{"shares":[]}`},
		{name: "audit", route: "**/api/audit**", hash: "/ui/v2/#/system/audit", tbody: "v2-au-body", emptyID: "v2-au-empty", body: `{"entries":[],"total":0}`},
		{name: "notify", route: "**/api/notify/history**", hash: "/ui/v2/#/system/notify", tbody: "v2-nt-body", emptyID: "v2-nt-empty", body: `{"entries":[]}`},
	}

	for _, tc := range cases {
		tc := tc
		release := make(chan struct{})
		held := make(chan struct{}, 1)
		if err := page.Route(tc.route, func(route playwright.Route) {
			select {
			case held <- struct{}{}:
			default:
			}
			<-release
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(tc.body),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", tc.route, err)
		}

		if _, err := page.Goto(baseURL + tc.hash); err != nil {
			t.Fatalf("%s 打开页面: %v", tc.name, err)
		}
		// 占位行必须出现，且空态隐藏。
		if werr := waitEval(page, `() => {
			const t = document.getElementById('`+tc.tbody+`');
			const e = document.getElementById('`+tc.emptyID+`');
			if (!t) { return false; }
			const tr = t.querySelector('tr');
			return !!tr && (tr.textContent || '').indexOf('加载中') >= 0 && !!e && e.hidden;
		}`); werr != nil {
			m, _ := page.Evaluate(`() => {
				const t = document.getElementById('`+tc.tbody+`');
				const tr = t && t.querySelector('tr');
				const e = document.getElementById('`+tc.emptyID+`');
				return { first: tr ? (tr.textContent || '').trim().slice(0, 16) : null, emptyHidden: e && e.hidden };
			}`, nil)
			t.Fatalf("%s 加载期间应显示「加载中…」且隐藏空态（实际 %v）: %v", tc.name, m, werr)
		}
		close(release)
		// 放行后：占位消失，真实结果（此处为空态）出现。
		if werr := waitEval(page, `() => {
			const t = document.getElementById('`+tc.tbody+`');
			const e = document.getElementById('`+tc.emptyID+`');
			if (!t) { return false; }
			const tr = t.querySelector('tr');
			const stillLoading = !!tr && (tr.textContent || '').indexOf('加载中') >= 0;
			return !stillLoading && !!e && !e.hidden;
		}`); werr != nil {
			m, _ := page.Evaluate(`() => {
				const t = document.getElementById('`+tc.tbody+`');
				const tr = t && t.querySelector('tr');
				const e = document.getElementById('`+tc.emptyID+`');
				return { first: tr ? (tr.textContent || '').trim().slice(0, 16) : null, emptyHidden: e && e.hidden };
			}`, nil)
			t.Fatalf("%s 放行后应清掉占位并显示真实空态（实际 %v）: %v", tc.name, m, werr)
		}
		_ = held
	}
}
