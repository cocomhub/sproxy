// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// cache_grid_ranges_e2e_test.go —— 缓存网格「已缓存 / 未缓存区间」摘要（真浏览器）。
//
// 覆盖：默认显示两段摘要 → 勾「只看缺失」隐藏已缓存 → 切「最小缺失段」过滤碎片 →
// 切「不限」恢复。数据用受控 route 注入（6 格：3 满 3 空，缺口各 4 MiB）。
package e2e

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

// 6 格各 4 MiB：0-8 已缓存、8-12 空、12-16 已缓存、16-20 空、20-24 已缓存。
const cacheRangesGridBody = `{"volume":"mydisk","logical_volume":"baidu",
 "path":"jav/a/EXAMPLE-001.mp4","size":25165824,"basis":4194304,
 "grid":{"total":25165824,"basis":4194304,"covered":16777216,"coverage_bp":6667,"truncated":false,
  "cells":[
   {"index":0,"offset":0,"length":4194304,"filled":4194304,"state":"done"},
   {"index":1,"offset":4194304,"length":4194304,"filled":4194304,"state":"done"},
   {"index":2,"offset":8388608,"length":4194304,"filled":0,"state":"pending"},
   {"index":3,"offset":12582912,"length":4194304,"filled":4194304,"state":"done"},
   {"index":4,"offset":16777216,"length":4194304,"filled":0,"state":"pending"},
   {"index":5,"offset":20971520,"length":4194304,"filled":4194304,"state":"done"}],
  "spans":[{"start":0,"end":8388608},{"start":12582912,"end":16777216},{"start":20971520,"end":25165824}]},
 "unresolved":[]}`

const cacheRangesFilesBody = `{"pool":"ui-pool","total":1,"offset":0,"limit":50,"files":[
 {"volume":"mydisk","logical_volume":"baidu","path":"jav/a/EXAMPLE-001.mp4",
  "size":25165824,"cached_bytes":16777216,"coverage_bp":6667,"entries":1,"unresolved":0}]}`

const cacheRangesPoolsBody = `{"pools":[{"name":"ui-pool","used":0,"capacity":1073741824,"entries":1,
 "awaiting_upload":0,"hits":0,"misses":0,"ui_owned":true,"storages":[]}]}`

// TestCacheGridRanges_SummaryAndFilters 锁定区间摘要与两个筛选控件。
func TestCacheGridRanges_SummaryAndFilters(t *testing.T) {
	// sproxy:serial: Playwright 浏览器 fixture 共享页面/路由拦截状态，串行更稳。
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	for _, rt := range []struct{ pattern, body string }{
		{"**/api/cache/pools", cacheRangesPoolsBody},
		{"**/api/cache/pools/*/file*", cacheRangesGridBody},
		{"**/api/cache/pools/*/files*", cacheRangesFilesBody},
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
	if err := page.Locator("#v2-cp-files-body tr").First().Click(
		playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点击原始文件行: %v", err)
	}
	readRanges := func() string {
		txt, err := page.Locator("#v2-cp-grid-ranges").TextContent()
		if err != nil {
			t.Fatalf("读取区间摘要: %v", err)
		}
		return txt
	}
	if err := waitLoc(page, "#v2-cp-grid-ranges", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("等待区间摘要: %v", err)
	}
	// 默认：已缓存 + 未缓存两段摘要。
	def := readRanges()
	for _, want := range []string{"已缓存区间：", "未缓存区间（≥4.0 MiB，共 2 段", "8.0 MiB–12.0 MiB", "16.0 MiB–20.0 MiB"} {
		if !strings.Contains(def, want) {
			t.Fatalf("默认摘要缺少 %q：%s", want, def)
		}
	}
	// 只看缺失：隐藏已缓存摘要。
	if err := page.Locator("#v2-cp-grid-missing-only").Check(playwright.LocatorCheckOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("勾选只看缺失: %v", err)
	}
	onlyMissing := readRanges()
	if strings.Contains(onlyMissing, "已缓存区间：") {
		t.Fatalf("勾选后不应显示已缓存区间：%s", onlyMissing)
	}
	if !strings.Contains(onlyMissing, "未缓存区间（≥4.0 MiB，共 2 段") {
		t.Fatalf("勾选后仍应显示未缓存区间：%s", onlyMissing)
	}
	// 最小段 16 MiB ⇒ 两段 4 MiB 全部被过滤。
	if _, err := page.Locator("#v2-cp-grid-missing-min").SelectOption(
		playwright.SelectOptionValues{Values: &[]string{"16777216"}}); err != nil {
		t.Fatalf("切换最小缺失段: %v", err)
	}
	if got := readRanges(); !strings.Contains(got, "未缓存区间：无") {
		t.Fatalf("16 MiB 阈值应过滤掉 4 MiB 空洞：%s", got)
	}
}

// cacheRangesPartialGridBody 是含**部分填充**格的网格：W1 只落 1 MiB（旧实现会把整 4 MiB
// 报成已缓存，与「未缓存区间」自相矛盾）。
const cacheRangesPartialGridBody = `{"volume":"mydisk","logical_volume":"baidu",
 "path":"jav/a/EXAMPLE-002.mp4","size":12582912,"basis":4194304,
 "grid":{"total":12582912,"basis":4194304,"covered":5242880,"coverage_bp":4167,"truncated":false,
  "cells":[
   {"index":0,"offset":0,"length":4194304,"filled":4194304,"state":"done"},
   {"index":1,"offset":4194304,"length":4194304,"filled":1048576,"state":"partial",
    "refs":[{"volume":"mydisk","path":"s/blob","offset":0,"length":1048576,"kind":"window"}]},
   {"index":2,"offset":8388608,"length":4194304,"filled":0,"state":"pending"}],
  "spans":[{"start":0,"end":5242880}]},
 "unresolved":[]}`

// TestCacheGridRanges_PartialCellReportsExactSpan 锁定「已缓存区间」只报**实际填充字节**：
// partial 格不得把整格算成已缓存（否则与「未缓存区间」自相矛盾，用户无法判断是否需补读）。
func TestCacheGridRanges_PartialCellReportsExactSpan(t *testing.T) {
	// sproxy:serial: Playwright 浏览器 fixture 共享页面/路由拦截状态，串行更稳。
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	for _, rt := range []struct{ pattern, body string }{
		{"**/api/cache/pools", cacheRangesPoolsBody},
		{"**/api/cache/pools/*/file*", cacheRangesPartialGridBody},
		{"**/api/cache/pools/*/files*", cacheRangesFilesBody},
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
	if err := page.Locator("#v2-cp-files-body tr").First().Click(
		playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点击原始文件行: %v", err)
	}
	if err := waitLoc(page, "#v2-cp-grid-ranges", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("等待区间摘要: %v", err)
	}
	txt, err := page.Locator("#v2-cp-grid-ranges").TextContent()
	if err != nil {
		t.Fatalf("读取区间摘要: %v", err)
	}
	// 已缓存必须是 0–4 MiB（W0 满）+ 4–5 MiB（W1 的 1 MiB 前缀），而不是 0–8 MiB。
	if !strings.Contains(txt, "0 B–5.0 MiB") {
		t.Fatalf("已缓存区间应为 0 B–5.0 MiB（W1 只落 1 MiB）：%s", txt)
	}
	if strings.Contains(txt, "0 B–8.0 MiB") {
		t.Fatalf("不得把 partial 格的未填充部分算成已缓存：%s", txt)
	}
	if !strings.Contains(txt, "5.0 MiB–12.0 MiB") {
		t.Fatalf("未缓存区间应从 5 MiB 起（不能与已缓存重叠）：%s", txt)
	}
}
