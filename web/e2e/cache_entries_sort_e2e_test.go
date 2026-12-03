// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// cache_entries_sort_e2e_test.go —— 条目浏览器排序下拉的行为锁定。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

const entriesSortPoolsBody = `{"pools":[{"name":"ui-pool","used":0,"capacity":536870912,
 "entries":3,"awaiting_upload":1,"hits":0,"misses":0,"ui_owned":true,
 "storages":[{"index":0,"root":"/tmp/c","used":0,"max_bytes":536870912,
   "available":1,"available_known":true,"unavailable":false}]}]}`

const entriesSortBody = `{"pool":"ui-pool","total":3,"offset":0,"limit":50,"entries":[
 {"volume":"mydisk","path":"s/ab/blob-old","owner":"alice","size":16,"state":"clean","storage":0,"access_at":1000},
 {"volume":"mydisk","path":"s/cd/blob-mid","owner":"alice","size":1024,"state":"unverified","storage":0,"access_at":2000},
 {"volume":"mydisk","path":"s/ef/blob-new","owner":"alice","size":4096,"state":"awaiting_upload","storage":0,"access_at":3000}]}`

// TestCacheEntriesSort_DropdownDrivesQuery 锁定条目浏览器排序下拉进入请求且换序回第一页。
func TestCacheEntriesSort_DropdownDrivesQuery(t *testing.T) {
	// sproxy:serial: Playwright 浏览器 fixture 共享页面/路由拦截状态，串行更稳。
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	var queries []string
	for _, rt := range []struct{ pattern, body string }{
		{"**/api/cache/pools", entriesSortPoolsBody},
		{"**/api/cache/pools/*/entries*", entriesSortBody},
	} {
		body := rt.body
		isEntries := strings.Contains(rt.pattern, "entries")
		if err := page.Route(rt.pattern, func(route playwright.Route) {
			if isEntries {
				queries = append(queries, route.Request().URL())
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
		playwright.LocatorLocatorOptions{HasText: "条目"}).Click(
		playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点击条目: %v", err)
	}
	if err := waitLoc(page, "#v2-cp-e-body tr", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("等待条目行: %v", err)
	}
	// 选择「最久未访问在前」⇒ 请求必须带 sort=access。
	if _, serr := page.Locator("#v2-cp-e-sort").SelectOption(
		playwright.SelectOptionValues{Values: &[]string{"access"}}); serr != nil {
		t.Fatalf("选择排序: %v", serr)
	}
	if _, werr := page.WaitForFunction(`() => true`, nil,
		playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(5000)}); werr != nil {
		t.Fatalf("等待: %v", werr)
	}
	found := false
	for _, u := range queries {
		if strings.Contains(u, "sort=access") && strings.Contains(u, "offset=0") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("排序下拉未进入请求（或缺 offset=0）：%v", queries)
	}
}
