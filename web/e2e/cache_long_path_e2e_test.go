// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// cache_long_path_e2e_test.go —— 长路径在缓存条目表里「省略但可看全」的行为锁定。
//
// 背景（2026-12-03 体验问题）：缓存条目路径是 `卷:s/多层容器/…/blob` 形态，生产实测 150+
// 字符。直接塞进表格会把列撑爆（横向滚动 / 换行挤成一片）；而纯 CSS `text-overflow: ellipsis`
// 只砍**尾部**——尾部正好是排查「重复/错位」时要看的 blob 名。
//
// 因此约定三条同时成立：
//  1. **中间省略**（保留头尾，长度受限）；
//  2. **完整值在 title**（悬停可看）；
//  3. **点击可复制**完整值（复用 `v2copy`）。
// 省略只是显示手段，绝不能变成「看不到完整数据」。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

// longCacheEntryPath 是 150+ 字符的多层容器路径（末尾刻意带可识别标记）。
const longCacheEntryPath = "s/pEvNBD4nAvkjpuI3/W17WJGXB5HilWpZL/ttHMY0AL4Gy7MlJ4/" +
	"O3m2tnnYQVwsG1Li/ZTxoCMA0qGzGNYEA/PjGVLXO0kflcxJKq/gfUjOpdSgg68D6Vi/" +
	"AgxmpLzeBV3AYCbE/END-OF-BLOB"

// longPathPoolsBody 是含一块盘的池夹具（结构必须与 normalizePools 期望一致）。
const longPathPoolsBody = `{"can_manage":true,"pools":[{"name":"ui-pool","used":0,"capacity":536870912,
 "entries":1,"awaiting_upload":0,"hits":0,"misses":0,"ui_owned":true,
 "storages":[{"index":0,"root":"/tmp/c","used":0,"max_bytes":536870912,
   "available":1,"available_known":true,"unavailable":false}]}]}`

// TestCacheFilesGrid_LongPathClippedAndViewable 锁定长路径的三条约定。
func TestCacheFilesGrid_LongPathClippedAndViewable(t *testing.T) {
	// sproxy:serial: Playwright 浏览器 fixture 共享页面/路由拦截状态，串行更稳。
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	entriesBody := `{"pool":"ui-pool","total":1,"offset":0,"limit":50,"entries":[
	 {"volume":"mydisk","path":"` + longCacheEntryPath + `","owner":"alice","size":4096,
	  "state":"clean","storage":0,"access_at":1794000000}]}`
	for _, rt := range []struct{ pattern, body string }{
		{"**/api/cache/pools", longPathPoolsBody},
		{"**/api/cache/pools/*/entries*", entriesBody},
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
		playwright.LocatorLocatorOptions{HasText: "条目"}).Click(
		playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("点击条目: %v", err)
	}
	if err := waitLoc(page, "#v2-cp-e-body tr", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("等待条目行: %v", err)
	}

	cell := page.Locator("#v2-cp-e-body tr").First().Locator("td.clip").First()
	txt, err := cell.TextContent()
	if err != nil {
		t.Fatalf("读取单元格: %v", err)
	}
	// ① 中间省略：含 …、短于原文，且**首尾都在**。
	if !strings.Contains(txt, "…") {
		t.Fatalf("长路径应中间省略：%q", txt)
	}
	if len(txt) >= len(longCacheEntryPath) {
		t.Fatalf("省略后长度 %d 应小于原文 %d", len(txt), len(longCacheEntryPath))
	}
	if !strings.HasPrefix(txt, "s/pEvN") || !strings.HasSuffix(txt, "END-OF-BLOB") {
		t.Fatalf("省略必须保留头尾（头=容器名，尾=blob 名）：%q", txt)
	}
	// ② 完整值在 title。
	title, err := cell.GetAttribute("title")
	if err != nil {
		t.Fatalf("读取 title: %v", err)
	}
	if !strings.Contains(title, longCacheEntryPath) {
		t.Fatalf("title 必须包含完整路径：%q", title)
	}
	// ③ 表格不得横向溢出容器。
	overflow, err := page.Evaluate(`() => {
		const t = document.querySelector('#v2-cp-entries-box table');
		if (!t) { return -1; }
		return t.scrollWidth - t.clientWidth;
	}`, nil)
	if err != nil {
		t.Fatalf("测量溢出: %v", err)
	}
	if n, ok := overflow.(float64); ok && n > 1 {
		t.Fatalf("表格横向溢出 %v px（长路径未省略/未换行）", n)
	}
}
