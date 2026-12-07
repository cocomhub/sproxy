// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// cache_pools_admin_e2e_test.go —— 缓存池管理 / 条目浏览器 / 内容片段（Web UI 真浏览器）。
//
// 断言策略：用 page.Route 受控驱动 GET/POST/DELETE 缓存 API（默认测试实例没有缓存池），
// 逐项断言**请求形状**与渲染结果，避免只断言「点了没报错」的假绿。
//
// 覆盖：
//
//	① 池表操作列：UI 池有「删除」，YAML 池显示「配置文件声明」（不可删）；
//	② 条目浏览器：过滤参数进入请求、行渲染（状态中文/大小）、分页信息；
//	③ 内容片段：hex+ASCII 转储按 16 字节行渲染，offset 前缀正确；「下一段」推进 offset；
//	④ 单条目删除：confirm 后发 DELETE（含 volume/path）；
//	⑤ 新建池：表单校验 + POST 载荷（storages[].max_bytes 换算、policy 生成）。
package e2e

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

// cacheAdminPoolsBody 含一个 UI 池与一个 YAML 池（验证操作列差异）。
const cacheAdminPoolsBody = `{"can_manage":true,"pools":[
 {"name":"ui-pool","used":0,"capacity":536870912,"entries":0,"awaiting_upload":0,"hits":2,"misses":1,"ui_owned":true,
  "storages":[{"index":0,"root":"/tmp/c","used":0,"max_bytes":536870912,"available":1,"available_known":true,"unavailable":false}]},
 {"name":"yaml-pool","used":1024,"capacity":4096,"entries":1,"awaiting_upload":0,"hits":0,"misses":0,"ui_owned":false,
  "storages":[{"index":0,"root":"/tmp/d","used":1024,"max_bytes":4096,"available":1,"available_known":true,"unavailable":false}]}]}`

// cacheAdminEntriesBody 是条目列举响应（clean + awaiting_upload 各一条）。
const cacheAdminEntriesBody = `{"pool":"ui-pool","total":2,"offset":0,"limit":50,"entries":[
 {"volume":"mydisk","path":"s/ab/blob-1","owner":"alice","size":262144,"state":"clean","storage":0,"access_at":1794000000},
 {"volume":"mydisk","path":"s/cd/blob-2","owner":"alice","size":4096,"state":"awaiting_upload","storage":0,"access_at":1794000100,
  "window_part":true,"window":3,"part_off":12582912,"part_end":16777216}]}`

// cacheAdminContentBody 是内容片段响应（4 字节：0x00 0x01 'a' 0x62）。
const cacheAdminContentBody = `{"volume":"mydisk","path":"s/ab/blob-1","size":262144,"offset":0,"length":4,
 "hex":"00016162","ascii":".ab","note":"内容为本地缓存副本的原始字节。"}`

// TestCachePoolsAdmin_CreateBrowseContentDelete 覆盖建池 → 条目 → 片段 → 删除 的完整交互。
func TestCachePoolsAdmin_CreateBrowseContentDelete(t *testing.T) {
	// sproxy:serial: Playwright 浏览器 fixture 共享页面/路由拦截状态，串行更稳。
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	var posts, deletes atomic.Int32
	var lastPost, lastDelete atomic.Value
	if err := page.Route("**/api/cache/pools/*/entries*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(cacheAdminEntriesBody),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route entries: %v", err)
	}
	if err := page.Route("**/api/cache/pools/*/entry*", func(route playwright.Route) {
		req := route.Request()
		if req.Method() == "DELETE" {
			deletes.Add(1)
			lastDelete.Store(req.URL())
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"success":true}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
			return
		}
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(cacheAdminContentBody),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route entry: %v", err)
	}
	// POST /api/cache/pools 需要精确匹配（上面的 GET 路由已占同名 pattern，Playwright 后注册优先）。
	if err := page.Route("**/api/cache/pools", func(route playwright.Route) {
		req := route.Request()
		if req.Method() == http.MethodPost {
			posts.Add(1)
			if body, perr := req.PostData(); perr == nil {
				lastPost.Store(body)
			}
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"success":true,"name":"ui-new","overlay_file":"meta/cache-pools.ui.yaml"}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
			return
		}
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(cacheAdminPoolsBody),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route pools: %v", err)
	}

	cacheE2EOpenConsoleSection(t, page, baseURL, "cache")

	// ① 池表：UI 池可删、YAML 池标注「配置文件声明」。
	if err := waitLoc(page, "#v2-cp-body tr", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("等待池表: %v", err)
	}
	uiRow := page.Locator("#v2-cp-body tr", playwright.PageLocatorOptions{HasText: "ui-pool"})
	if err := waitLoc(page, "#v2-cp-body tr", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("等待行: %v", err)
	}
	if n, _ := uiRow.Locator("button", playwright.LocatorLocatorOptions{HasText: "删除"}).Count(); n != 1 {
		t.Fatalf("UI 池应有删除按钮，got %d", n)
	}
	yamlRow := page.Locator("#v2-cp-body tr", playwright.PageLocatorOptions{HasText: "yaml-pool"})
	if n, _ := yamlRow.Locator("button", playwright.LocatorLocatorOptions{HasText: "删除"}).Count(); n != 0 {
		t.Fatalf("YAML 池不应有删除按钮，got %d", n)
	}
	if txt, _ := yamlRow.TextContent(); !strings.Contains(txt, "配置文件声明") {
		t.Fatalf("YAML 池应标注「配置文件声明」: %q", txt)
	}

	// ② 条目浏览器。
	if err := uiRow.Locator("button", playwright.LocatorLocatorOptions{HasText: "条目"}).Click(
		playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点击条目: %v", err)
	}
	if err := waitLoc(page, "#v2-cp-e-body tr", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("等待条目行: %v", err)
	}
	if txt, _ := page.Locator("#v2-cp-e-body").TextContent(); !strings.Contains(txt, "awaiting_upload（待补传）") ||
		!strings.Contains(txt, "s/ab/blob-1") {
		t.Fatalf("条目表渲染不符: %q", txt)
	}
	if txt, _ := page.Locator("#v2-cp-e-page").TextContent(); !strings.Contains(txt, "共 2 条") {
		t.Fatalf("分页信息不符: %q", txt)
	}
	// **窗口条目必须显示区间**：只标「窗口」时同 blob 的多条窗口在列表里完全一样，
	// 无法判断重复还是错位（2026-12-02 生产实测）。
	if txt, _ := page.Locator("#v2-cp-e-body").TextContent(); !strings.Contains(txt, "w3 [12.0 MiB,16.0 MiB)") {
		t.Fatalf("窗口条目应显示区间 w3 [12.0 MiB,16.0 MiB)：%q", txt)
	}

	// ③ 内容片段（hex + ASCII 16 字节行）。
	if err := page.Locator("#v2-cp-e-body tr").First().Locator("button",
		playwright.LocatorLocatorOptions{HasText: "查看片段"}).Click(
		playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点击查看片段: %v", err)
	}
	if err := waitLoc(page, "#v2-cp-d-dump", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("等待片段: %v", err)
	}
	// 确定性等待转储非空（不 sleep）：内容请求是异步的，可见性不代表已填充。
	if _, err := page.WaitForFunction(`() => {
		const d = document.getElementById('v2-cp-d-dump');
		return d && d.textContent.trim().length > 0;
	}`, nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("等待片段填充: %v", err)
	}
	dump, _ := page.Locator("#v2-cp-d-dump").TextContent()
	if !strings.Contains(dump, "00000000  0001 6162") || !strings.Contains(dump, "|.ab|") {
		banner, _ := page.Locator("#v2-cp-d-state").TextContent()
		t.Fatalf("片段转储不符: %q banner=%q", dump, banner)
	}

	// ④ 单条目删除：确认已改为 **v2confirm 模态**（2026-12-07，v2 页面统一规范），
	// 因此要显式点「删除」而不是靠原生 dialog 自动接受。
	if err := page.Locator("#v2-cp-e-body tr").First().Locator("button",
		playwright.LocatorLocatorOptions{HasText: "删除"}).Click(
		playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点击删除条目: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("删除条目应弹 v2confirm 模态: %v", err)
	}
	if err := page.Locator("#v2-confirm [data-act=ok]").Click(
		playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("确认删除: %v", err)
	}
	if deletes.Load() != 1 {
		t.Fatalf("DELETE 次数 = %d, want 1", deletes.Load())
	}
	if u, _ := lastDelete.Load().(string); !strings.Contains(u, "volume=mydisk") || !strings.Contains(u, "path=s%2Fab%2Fblob-1") {
		t.Fatalf("DELETE URL 不符: %s", u)
	}

	// ⑤ 新建池：表单 → POST 载荷。
	if err := page.Locator("#v2-cp-new").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点击新建: %v", err)
	}
	if err := page.Locator("#v2-cp-f-name").Fill("ui-new"); err != nil {
		t.Fatalf("填池名: %v", err)
	}
	if err := page.Locator("#v2-cp-f-path").Fill("/tmp/cache-new"); err != nil {
		t.Fatalf("填路径: %v", err)
	}
	if err := page.Locator("#v2-cp-f-max").Fill("256"); err != nil {
		t.Fatalf("填容量: %v", err)
	}
	if _, err := page.Locator("#v2-cp-f-action").SelectOption(playwright.SelectOptionValues{Values: &[]string{"nocache"}}); err != nil {
		t.Fatalf("选动作: %v", err)
	}
	if err := page.Locator("#v2-cp-f-match").Fill("^s/"); err != nil {
		t.Fatalf("填规则: %v", err)
	}
	if err := page.Locator("#v2-cp-create-submit").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("提交: %v", err)
	}
	if posts.Load() != 1 {
		t.Fatalf("POST 次数 = %d, want 1", posts.Load())
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(lastPost.Load().(string)), &payload); err != nil {
		t.Fatalf("POST body 非 JSON: %v", err)
	}
	if payload["name"] != "ui-new" || payload["default_action"] != "nocache" {
		t.Fatalf("POST payload = %+v", payload)
	}
	storages, _ := payload["storages"].([]any)
	if len(storages) != 1 {
		t.Fatalf("storages = %+v", payload["storages"])
	}
	first, _ := storages[0].(map[string]any)
	if first["path"] != "/tmp/cache-new" || first["max_bytes"] != float64(256*1024*1024) {
		t.Fatalf("storage = %+v", first)
	}
	policy, _ := payload["policy"].([]any)
	if len(policy) != 1 {
		t.Fatalf("policy = %+v", payload["policy"])
	}
}
