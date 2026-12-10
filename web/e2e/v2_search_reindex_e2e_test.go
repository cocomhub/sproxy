// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_search_reindex_e2e_test.go —— 搜索 0 匹配时的可执行出路。
//
// 缺陷背景（2026-12-10 真实浏览器实测）：搜索走内存索引，列表走实时扫描；刚上传或非正常
// 退出后索引可能落后 ⇒ 列表里能看见文件、搜索却说「没有匹配」，且没有任何修复入口。

import (
	"net/http"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_EmptySearchOffersReindexAndRetries(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	if err := page.Route("**/api/files/search**", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"files":[],"total":0}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route search: %v", err)
	}
	// 用**通道**记录命中（而不是计数 + 立即断言）：点击后请求是异步发出的，
	// 批量并行跑时「立刻读计数」会读到 0（实测只在全量批次里红）。
	refreshHit := make(chan struct{}, 4)
	if err := page.Route("**/api/volumes/refresh**", func(route playwright.Route) {
		select {
		case refreshHit <- struct{}{}:
		default:
		}
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"running":false}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route refresh: %v", err)
	}
	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("打开文件页: %v", err)
	}
	if err := waitLoc(page, "#v2-search", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("搜索框未渲染: %v", err)
	}

	if err := page.Locator("#v2-search").Fill("zzz-no-such"); err != nil {
		t.Fatalf("输入搜索词: %v", err)
	}
	if err := page.Keyboard().Press("Enter"); err != nil {
		t.Fatalf("提交搜索: %v", err)
	}

	// ① 空搜索必须给出「重建索引并重试」且说明原因（索引可能落后于实时列表）。
	if werr := waitEval(page, `() => {
		const btn = document.getElementById('v2-files-reindex');
		const txt = (document.getElementById('v2-files-state-text') || {}).textContent || '';
		return !!btn && btn.getClientRects().length > 0 && btn.textContent.indexOf('重建索引') >= 0 &&
			txt.indexOf('索引可能尚未包含') >= 0;
	}`); werr != nil {
		got, _ := page.Evaluate(`() => {
			const b = document.getElementById('v2-files-reindex');
			const t = (document.getElementById('v2-files-state-text') || {}).textContent;
			return { btn: b ? b.textContent : null, vis: b ? b.getClientRects().length > 0 : null, text: t };
		}`, nil)
		t.Fatalf("空搜索应给重建入口与说明（实际 %v）: %v", got, werr)
	}

	// ② 点它 ⇒ 触发卷索引重建（forceRefresh），且搜索词保留、自动重搜。
	before, _ := page.Evaluate(`() => (document.getElementById('v2-search') || {}).value`, nil)
	if err := page.Locator("#v2-files-reindex").Click(); err != nil {
		t.Fatalf("点重建索引: %v", err)
	}
	if werr := waitEval(page, `() => !!(document.getElementById('v2-search') || {}).value && (document.getElementById('v2-search').value === '`+before.(string)+`')`); werr != nil {
		t.Fatalf("重建后搜索词应保留（便于自动重搜）: %v", werr)
	}
	select {
	case <-refreshHit:
	case <-time.After(10 * time.Second):
		t.Fatalf("点「重建索引并重试」必须真的触发 /api/volumes/refresh（10s 内未观察到）")
	}
}
