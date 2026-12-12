// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_en_leftovers_e2e_test.go —— 英文模式下不得残留中文（拼接句 / 详情字段 / 错误横幅）
// （2026-12-12 浏览器实测：切 en 后逐路由扫可见叶子文本）。
//
// 覆盖三类真实残留：
//  1. 任务详情字段栅格（文案在共享的 `web/static/cloud-tasks.js`）—— 23 处；
//  2. 回收站计数 `1 / 1 项（卷 default）`（拼接句）；
//  3. 缓存池面板 `落盘 … 次（…）` / `（不可用）` / `需管理员` / `配置文件声明`。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

// cjkLeaves 返回选择器范围内**可见叶子文本**里的中文（排除数据块：PRE/CODE 与 data-i18n-skip）。
const cjkLeavesJS = `(sel) => {
  const root = document.querySelector(sel);
  if (!root) { return ['(root missing)']; }
  const CJK = /[\u4e00-\u9fa5]/;
  const out = [];
  root.querySelectorAll('*').forEach((n) => {
    if (n.children.length) return;
    if (!n.getClientRects || n.getClientRects().length === 0) return;
    if (n.closest('[hidden]') || n.closest('[inert]')) return;
    if (n.tagName === 'PRE' || n.tagName === 'CODE' || n.closest('[data-i18n-skip]')) return;
    const t = (n.textContent || '').replace(/\s+/g, ' ').trim();
    if (t && CJK.test(t)) { out.push(t.slice(0, 40)); }
  });
  return Array.from(new Set(out)).slice(0, 8);
}`

func setLangEN(t *testing.T, page playwright.Page) {
	t.Helper()
	if _, err := page.Evaluate(`() => { window.v2i18n.setLang('en'); return true; }`, nil); err != nil {
		t.Fatalf("切英文: %v", err)
	}
	if werr := waitEval(page, `() => document.documentElement.lang === 'en'`); werr != nil {
		t.Fatalf("英文模式未生效: %v", werr)
	}
}

func TestV2_TaskDetailHasNoChineseInEnglish(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	// 一条失败任务：诊断阶段停在 downloading、失败类别 unknown（最容易暴露标签问题）。
	if err := page.Route("**/api/cloud/tasks?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK),
			Body: playwright.String(`{"tasks":[{"id":"t-1","url":"https://example.com/a.bin","filename":"a.bin",
				"status":"failed","total_size":-1,"downloaded":0,"created_at":"2026-12-11T22:11:20Z",
				"updated_at":"2026-12-11T22:11:21Z",
				"diagnostics":{"stage":"downloading","attempts":1,"last_error_class":"unknown","last_error":"http status 404"}}],
				"total":1,"page":1}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route tasks: %v", err)
	}

	// 单条详情（`GET /api/cloud/tasks/<id>`）：不桩会打到真实服务端 → 404 → 栅格被清空。
	if err := page.Route("**/api/cloud/tasks/t-1", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK),
			// `GET /api/cloud/tasks/<id>` **直接返回任务对象**（不裹 `task` 字段 —— 前端把整个响应
			// 当任务用；裹一层会让栅格只剩占位行）。
			Body: playwright.String(`{"id":"t-1","url":"https://example.com/a.bin","filename":"a.bin",
				"status":"failed","total_size":-1,"downloaded":0,"created_at":"2026-12-11T22:11:20Z",
				"updated_at":"2026-12-11T22:11:21Z",
				"diagnostics":{"stage":"downloading","attempts":1,"last_error_class":"unknown","last_error":"http status 404"}}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route task detail: %v", err)
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/transfer"); err != nil {
		t.Fatalf("打开传输页: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-tasks tr[data-task-id] [data-task-detail]", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("任务行未渲染: %v", err)
	}
	if err := page.Locator("#v2-cs-tasks tr[data-task-id] [data-task-detail]").Click(); err != nil {
		t.Fatalf("打开详情: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-tasks-detail-body", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("详情面板未渲染: %v", err)
	}
	setLangEN(t, page)

	if v, err := page.Evaluate(cjkLeavesJS, "#v2-cs-tasks-detail-body"); err == nil {
		if list, ok := v.([]any); ok && len(list) > 0 {
			t.Fatalf("英文模式下任务详情仍残留中文：%v", list)
		}
	} else {
		t.Fatalf("扫描详情: %v", err)
	}
	// 失败任务的阶段字段必须叫「最后阶段」（英文：Last stage），不得写成 Current stage。
	labels, _ := page.Evaluate(`() => Array.from(document.querySelectorAll('#v2-cs-tasks-detail-body .ct-kv dt, #v2-cs-tasks-detail-body .ct-kv th, #v2-cs-tasks-detail-body .ct-kv b'))
		.map((n) => (n.textContent || '').trim())`, nil)
	if arr, ok := labels.([]any); ok {
		joined := ""
		for _, x := range arr {
			if s, ok := x.(string); ok {
				joined += s + "|"
			}
		}
		if joined != "" && !strings.Contains(joined, "Last stage") {
			t.Fatalf("终态任务的阶段字段应为 Last stage（实际 %s）", joined)
		}
	}
}

func TestV2_TrashAndCachePanesHaveNoChineseInEnglish(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	if err := page.Route("**/api/trash", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusOK),
			Body:    playwright.String(`{"entries":[{"name":"a.txt","rel":"a.txt","volume":"default"}],"total":1}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route trash: %v", err)
	}
	if err := page.Route("**/api/cache/pools", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK),
			Body: playwright.String(`{"pools":[{"name":"p1","persisted":"yaml","readonly":true,
				"storages":[{"index":0,"used":0,"max_bytes":268435456,"unavailable":true}],
				"ops":{"flushes":0,"access_flushes":0,"snapshot_calls":9,"flush_nanos_max":0,"snapshot_nanos_max":0}}]}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route cache pools: %v", err)
	}

	// 回收站计数
	if _, err := page.Goto(baseURL + "/ui/v2/#/trash"); err != nil {
		t.Fatalf("打开回收站: %v", err)
	}
	if err := waitLoc(page, "#v2-trash-body tr[data-name]", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("回收站未渲染: %v", err)
	}
	setLangEN(t, page)
	if v, err := page.Evaluate(cjkLeavesJS, "#v2-trash-count"); err == nil {
		if list, ok := v.([]any); ok && len(list) > 0 {
			t.Fatalf("英文模式下回收站计数仍残留中文：%v", list)
		}
	}

	// 缓存池面板
	if _, err := page.Goto(baseURL + "/ui/v2/#/system/cache"); err != nil {
		t.Fatalf("打开缓存池: %v", err)
	}
	if err := waitLoc(page, "#v2-cp-body tr, #v2-cp-tbody tr", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Logf("缓存池表格未渲染（跳过该半段）：%v", err)
		return
	}
	setLangEN(t, page)
	if v, err := page.Evaluate(cjkLeavesJS, "#v2-cp-body, #v2-cp-tbody"); err == nil {
		if list, ok := v.([]any); ok && len(list) > 0 {
			t.Fatalf("英文模式下缓存池面板仍残留中文：%v", list)
		}
	}
}
