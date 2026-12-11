// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_detail_loading_e2e_test.go —— 抽屉/详情面板的两条回归（2026-12-11 真实浏览器实测）：
//
//  1. 任务详情「点击即反馈」：面板立刻出现并显示「加载中…」，栅格先清空（不显示上一条任务）；
//     失败时同样只留错误文本。
//  2. 卷详情「失败 ≠ 暂无可调配置」：500 时不得渲染「此卷暂无可调配置」，概览 kv 也要清空。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_TaskDetailShowsLoadingImmediately(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	list := `{"tasks":[{"id":"tk-1","filename":"a.bin","status":"failed","total_size":10,"downloaded":0}],"total":1,"volume_counts":{}}`
	if err := page.Route("**/api/cloud/tasks?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(list),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route tasks: %v", err)
	}
	release := make(chan struct{})
	if err := page.Route("**/api/cloud/tasks/tk-1", func(route playwright.Route) {
		<-release
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusOK),
			Body:    playwright.String(`{"id":"tk-1","filename":"a.bin","status":"failed","total_size":10,"downloaded":0}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route detail: %v", err)
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/transfer"); err != nil {
		t.Fatalf("打开传输页: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-tasks tr[data-task-id]", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("任务行未渲染: %v", err)
	}
	if err := page.Locator("#v2-cs-tasks tr[data-task-id] [data-task-detail]").Click(); err != nil {
		t.Fatalf("点详情: %v", err)
	}
	// 响应被挂住期间：面板必须已经打开、JSON 区显示「加载中…」、栅格隐藏。
	if werr := waitEval(page, `() => {
		const box = document.getElementById('v2-cs-tasks-detail');
		const pre = document.getElementById('v2-cs-tasks-detail-json');
		const body = document.getElementById('v2-cs-tasks-detail-body');
		return !!box && !box.hidden && (pre.textContent || '').trim() === '加载中…' && !!body && body.hidden;
	}`); werr != nil {
		m, _ := page.Evaluate(`() => {
			const box = document.getElementById('v2-cs-tasks-detail');
			const pre = document.getElementById('v2-cs-tasks-detail-json');
			const body = document.getElementById('v2-cs-tasks-detail-body');
			return { open: box && !box.hidden, pre: pre && pre.textContent.trim().slice(0, 20), bodyHidden: body && body.hidden };
		}`, nil)
		t.Fatalf("点详情后必须立刻显示面板 + 加载中（实际 %v）: %v", m, werr)
	}
	close(release)
	if werr := waitEval(page, `() => {
		const pre = document.getElementById('v2-cs-tasks-detail-json');
		const body = document.getElementById('v2-cs-tasks-detail-body');
		return (pre.textContent || '').indexOf('tk-1') >= 0 && !!body && !body.hidden;
	}`); werr != nil {
		t.Fatalf("放行后应渲染详情: %v", werr)
	}
}

func TestV2_VolumeDetailFailureIsNotEmptiness(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	vols := `{"volumes":[{"name":"main","type":"local","mode":"deny","capacity":0,"usage":1,"usage_known":true}]}`
	if err := page.Route("**/api/volumes", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(vols),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route volumes: %v", err)
	}
	if err := page.Route("**/api/volumes/main/detail", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusInternalServerError), Body: playwright.String(`{"error":"boom"}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route detail: %v", err)
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/system/volumes"); err != nil {
		t.Fatalf("打开卷分区: %v", err)
	}
	if err := waitLoc(page, "#v2-vl-body tr button", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("卷行未渲染: %v", err)
	}
	// 打开详情（按钮文本「详情」）。
	if _, err := page.Evaluate(`() => {
		const b = [...document.querySelectorAll('#v2-vl-body tr button')].find((x) => x.textContent.trim() === '详情');
		if (!b) { return false; }
		b.click();
		return true;
	}`, nil); err != nil {
		t.Fatalf("打开卷详情: %v", err)
	}
	if werr := waitEval(page, `() => {
		const empty = document.getElementById('v2-vd-empty');
		const state = document.getElementById('v2-vd-state');
		const info = document.getElementById('v2-vd-info');
		const sections = document.getElementById('v2-vd-sections');
		return !!state && !state.hidden && !!empty && empty.hidden &&
			!!info && (info.textContent || '').trim() === '' &&
			!!sections && (sections.textContent || '').trim() === '';
	}`); werr != nil {
		m, _ := page.Evaluate(`() => {
			const empty = document.getElementById('v2-vd-empty');
			const state = document.getElementById('v2-vd-state');
			const info = document.getElementById('v2-vd-info');
			const sections = document.getElementById('v2-vd-sections');
			return {
				emptyHidden: empty && empty.hidden,
				state: state && state.textContent.trim().slice(0, 24),
				info: info && info.textContent.trim().slice(0, 24),
				sections: sections && sections.textContent.trim().slice(0, 24),
			};
		}`, nil)
		t.Fatalf("卷详情失败时不得显示「暂无可调配置」（实际 %v）: %v", m, werr)
	}
}
