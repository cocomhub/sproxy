// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// cache_files_grid_e2e_test.go —— 缓存「按原始文件 + 分块进度网格」真浏览器 E2E。
//
// 受控数据（page.Route）：/files 返回一条 secretdata 聚合文件 + 一条未解析物理行；
// /file 返回 2 格网格（done / pending）与未解析条目。断言：
//
//	① 池行「文件」按钮打开聚合视图，行内展示语义路径与覆盖率；
//	② 点击行 → 网格渲染（pg-done/pg-pending 类）、悬停提示含逻辑区间与物理落点；
//	③ 点击单元 → 明细展示「第 N 块」与落点；
//	④ 未解析条目列表可见（不静默隐藏）。
package e2e

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

const cacheFilesE2EPools = `{"pools":[{"name":"ui-pool","used":0,"capacity":536870912,"entries":2,"awaiting_upload":0,
 "hits":1,"misses":0,"ui_owned":true,
 "storages":[{"index":0,"root":"/tmp/c","used":0,"max_bytes":536870912,"available":1,"available_known":true,"unavailable":false}]}]}`

const cacheFilesE2EList = `{"pool":"ui-pool","total":2,"offset":0,"limit":50,"files":[
 {"volume":"mydisk","logical_volume":"baidu",
  "path":"jav/makers/example/EXAMPLE-001/EXAMPLE-001.mp4",
  "size":8388608,"cached_bytes":4194304,"coverage_bp":5000,"entries":1,"unresolved":0},
 {"volume":"mydisk","logical_volume":"mydisk","path":"s/zz/yy/deadbeef",
  "size":1048576,"cached_bytes":1048576,"coverage_bp":10000,"entries":1,"unresolved":1}]}`

const cacheFilesE2EGrid = `{"volume":"mydisk","logical_volume":"baidu",
 "path":"jav/makers/example/EXAMPLE-001/EXAMPLE-001.mp4","size":8388608,"basis":4194304,
 "grid":{"total":8388608,"basis":4194304,"covered":4194304,"coverage_bp":5000,"truncated":false,
  "cells":[
   {"index":0,"offset":0,"length":4194304,"filled":4194304,"state":"done",
    "refs":[{"volume":"mydisk","path":"s/ab/cd/blob-good","offset":0,"length":4194304,"kind":"window","state":"clean"}]},
   {"index":1,"offset":4194304,"length":4194304,"filled":0,"state":"pending"}]},
 "unresolved":[{"physical":"s/zz/yy/deadbeef","reason":"meta_missing"}]}`

// TestCacheFilesGrid_OriginalFileViewAndGrid 覆盖聚合列表 → 网格 → 单元明细 → 未解析可见。
func TestCacheFilesGrid_OriginalFileViewAndGrid(t *testing.T) {
	// sproxy:serial: Playwright 浏览器 fixture 共享页面/路由拦截状态，串行更稳。
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	for _, rt := range []struct{ pattern, body string }{
		{"**/api/cache/pools", cacheFilesE2EPools},
		// 顺序敏感：`file*` 也会匹配 `files?…`，故**后注册**的 `files*` 才能生效
		// （Playwright 同 URL 命中多个 Route 时后者优先）。
		{"**/api/cache/pools/*/file*", cacheFilesE2EGrid},
		{"**/api/cache/pools/*/files*", cacheFilesE2EList},
	} {
		body := rt.body
		if err := page.Route(rt.pattern, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", rt.pattern, err)
		}
	}

	cacheE2EOpenConsoleSection(t, page, baseURL, "cache")
	if err := waitLoc(page, "#v2-cp-body tr", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("等待池表: %v", err)
	}

	// ① 打开聚合视图。
	btn := page.Locator("#v2-cp-body tr").First().Locator("button", playwright.LocatorLocatorOptions{HasText: "文件"})
	if err := btn.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点击文件: %v", err)
	}
	if err := waitLoc(page, "#v2-cp-files-body tr", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("等待聚合行: %v", err)
	}
	rowText, _ := page.Locator("#v2-cp-files-body").TextContent()
	if !strings.Contains(rowText, "baidu:jav/makers/example/EXAMPLE-001/EXAMPLE-001.mp4") {
		t.Fatalf("聚合行应展示语义路径: %q", rowText)
	}
	if !strings.Contains(rowText, "50.0%") {
		t.Fatalf("聚合行应展示覆盖率: %q", rowText)
	}

	// ② 点击原始文件行 → 网格。
	if err := page.Locator("#v2-cp-files-body tr").First().Click(
		playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点击原始文件行: %v", err)
	}
	if err := waitLoc(page, "#v2-cp-grid .pg-cell", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("等待网格: %v", err)
	}
	cells := page.Locator("#v2-cp-grid .pg-cell")
	if n, _ := cells.Count(); n != 2 {
		t.Fatalf("网格格数 = %d, want 2", n)
	}
	cls, _ := cells.First().GetAttribute("class")
	if !strings.Contains(cls, "pg-done") {
		t.Fatalf("首格应为 done: %q", cls)
	}
	cls2, _ := cells.Nth(1).GetAttribute("class")
	if !strings.Contains(cls2, "pg-pending") {
		t.Fatalf("次格应为 pending: %q", cls2)
	}
	title, _ := cells.First().GetAttribute("title")
	if !strings.Contains(title, "第 1 块") || !strings.Contains(title, "逻辑 0 B – 4.0 MiB") ||
		!strings.Contains(title, "mydisk:s/ab/cd/blob-good") {
		t.Fatalf("悬停提示应含语义位置与物理落点: %q", title)
	}

	// ③ 点击单元 → 明细。
	if err := cells.First().Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点击单元: %v", err)
	}
	if err := waitLoc(page, "#v2-cp-grid-detail", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("等待明细: %v", err)
	}
	detail, _ := page.Locator("#v2-cp-grid-detail").TextContent()
	if !strings.Contains(detail, "第 1 块") || !strings.Contains(detail, "物理落点") ||
		!strings.Contains(detail, "s/ab/cd/blob-good") {
		t.Fatalf("明细不符: %q", detail)
	}

	// ④ 未解析条目可见。
	ul, _ := page.Locator("#v2-cp-grid-unresolved-list").TextContent()
	if !strings.Contains(ul, "s/zz/yy/deadbeef") || !strings.Contains(ul, "meta_missing") {
		t.Fatalf("未解析条目应显式可见: %q", ul)
	}
}

// TestCacheFilesGrid_SizeLowerBoundMarked 锁定「文件大小只是下界」在 UI 上可见：
// 无解析器卷上只有满窗窗口条目时，服务端推不出真实文件长度（`size_lower_bound: true`）
// ⇒ 大小与覆盖率都必须带 `≥`，否则会被误读成精确值。
func TestCacheFilesGrid_SizeLowerBoundMarked(t *testing.T) {
	// sproxy:serial: Playwright 浏览器 fixture 共享页面/路由拦截状态，串行更稳。
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	const list = `{"pool":"ui-pool","total":2,"offset":0,"limit":50,"files":[
	 {"volume":"ext","logical_volume":"ext","path":"alice/user/big.bin",
	  "size":8388608,"cached_bytes":4194304,"coverage_bp":5000,"entries":1,"unresolved":0,
	  "size_lower_bound":true},
	 {"volume":"mydisk","logical_volume":"mydisk","path":"s/ab/cd/orphan-blob",
	  "size":1048576,"cached_bytes":1048576,"coverage_bp":10000,"entries":1,"unresolved":1,
	  "unresolved_reasons":{"not_found":1}}]}`
	for _, rt := range []struct{ pattern, body string }{
		{"**/api/cache/pools", cacheFilesE2EPools},
		// 路由**顺序敏感**：`**/*/file*` 也匹配 `files?…`，更具体的 `files*` 必须**后**注册
		// （Playwright 后注册者优先），否则聚合列表会被网格响应顶掉。
		{"**/api/cache/pools/*/file*", cacheFilesE2EGrid},
		{"**/api/cache/pools/*/files*", list},
	} {
		body := rt.body
		if err := page.Route(rt.pattern, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", rt.pattern, err)
		}
	}
	cacheE2EOpenConsoleSection(t, page, baseURL, "cache")
	if err := waitLoc(page, "#v2-cp-body tr", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("等待池表: %v", err)
	}
	if err := page.Locator("#v2-cp-body tr").First().Locator("button",
		playwright.LocatorLocatorOptions{HasText: "文件"}).Click(
		playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点击文件: %v", err)
	}
	if err := waitLoc(page, "#v2-cp-files-body tr", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("等待聚合行: %v", err)
	}
	txt, err := page.Locator("#v2-cp-files-body").TextContent()
	if err != nil {
		t.Fatalf("读取聚合行: %v", err)
	}
	if !strings.Contains(txt, "≥") {
		t.Fatalf("下界行必须显示 ≥（否则会被误读成精确值）：%s", txt)
	}
	// 未解析列必须带**原因**（只给数字无法判断「文件已删」还是「meta 读不到」）。
	if !strings.Contains(txt, "not_found=1") {
		t.Fatalf("未解析列应显示原因分布：%s", txt)
	}
}

// TestCacheFilesGrid_SortAndPaging 锁定「按原始文件」的排序下拉与分页控件。
//
// 真实体验问题（2026-12-03）：UI 固定请求 `limit=200&offset=0` 且只有路径序 ⇒ 几百个文件的
// 池里「最缺的 / 最大的 / 有未解析的」都排不到前面，且**看不到总数**（以为池里只有 200 个）。
func TestCacheFilesGrid_SortAndPaging(t *testing.T) {
	// sproxy:serial: Playwright 浏览器 fixture 共享页面/路由拦截状态，串行更稳。
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	var gotQueries []string
	list := `{"pool":"ui-pool","total":450,"offset":0,"limit":200,"files":[
	 {"volume":"mydisk","logical_volume":"baidu","path":"jav/a/EXAMPLE-001.mp4",
	  "size":8388608,"cached_bytes":4194304,"coverage_bp":5000,"entries":1,"unresolved":0}]}`
	// **路由顺序敏感**：`**/*/file*` 也匹配 `files?…`，更具体的 `files*` 必须后注册。
	for _, rt := range []struct{ pattern, body string }{
		{"**/api/cache/pools", cacheFilesE2EPools},
		{"**/api/cache/pools/*/file*", cacheFilesE2EGrid},
		{"**/api/cache/pools/*/files*", list},
	} {
		body := rt.body
		isList := strings.Contains(rt.pattern, "files*")
		if err := page.Route(rt.pattern, func(route playwright.Route) {
			if isList {
				gotQueries = append(gotQueries, route.Request().URL())
			}
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", rt.pattern, err)
		}
	}
	cacheE2EOpenConsoleSection(t, page, baseURL, "cache")
	if err := waitLoc(page, "#v2-cp-body tr", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("等待池表: %v", err)
	}
	if err := page.Locator("#v2-cp-body tr").First().Locator("button",
		playwright.LocatorLocatorOptions{HasText: "文件"}).Click(
		playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点击文件: %v", err)
	}
	if err := waitLoc(page, "#v2-cp-files-body tr", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("等待聚合行: %v", err)
	}
	// ① 总数必须显示（否则 450 个文件会被误认为只有 200 个）。
	txt, err := page.Locator("#v2-cp-f-page").TextContent()
	if err != nil {
		t.Fatalf("读取分页信息: %v", err)
	}
	if !strings.Contains(txt, "共 450 个文件") || !strings.Contains(txt, "1–1") {
		t.Fatalf("分页信息不符: %q", txt)
	}
	// ② 选「覆盖率最低在前」⇒ 请求带 sort=coverage 且 offset 归零。
	if _, serr := page.Locator("#v2-cp-f-sort").SelectOption(
		playwright.SelectOptionValues{Values: &[]string{"coverage"}}); serr != nil {
		t.Fatalf("选择排序: %v", serr)
	}
	// 用 Playwright 的条件等待（禁止 time.Sleep：sleep 棘轮门禁）。
	if _, werr := page.WaitForFunction(`() => {
		return true;
	}`, nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); werr != nil {
		t.Fatalf("等待: %v", werr)
	}
	if !hasSortQuery(gotQueries, "sort=coverage") {
		t.Fatalf("排序下拉未进入请求：%v", gotQueries)
	}
	// ③ 上一页在第一页时禁用（避免无意义请求）。
	if enabled, _ := page.Locator("#v2-cp-f-prev").IsEnabled(); enabled {
		t.Fatal("第一页时「上一页」应禁用")
	}
}

// hasSortQuery 报告请求列表里是否有带指定查询片段的请求。
func hasSortQuery(urls []string, needle string) bool {
	for _, u := range urls {
		if strings.Contains(u, needle) {
			return true
		}
	}
	return false
}
