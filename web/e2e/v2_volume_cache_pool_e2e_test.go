// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

// TestV2_CreateVolumeCachePoolWritesNestedExtra 锁建卷对话框的「本地缓存池」下拉：
// 远程卷可选择缓存池并写入嵌套 extra.cache.pool（不再依赖扁平 key=value 猜点号）；
// 封装/密钥卷隐藏该字段。
func TestV2_CreateVolumeCachePoolWritesNestedExtra(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	backends := `{"backends":[` +
		`{"type":"webdav","fields":[{"key":"url","label":"URL","type":"text","required":true}]},` +
		`{"type":"secretdata","fields":[{"key":"target","label":"底层卷","type":"volume-select","required":true}]}]}`
	if err := page.Route("**/api/backends", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(backends),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route backends: %v", err)
	}
	if err := page.Route("**/api/cache/pools", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"pools":[{"name":"p1"},{"name":"p2"}]}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route cache pools: %v", err)
	}
	var gotBody map[string]any
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user*", "**/api/ui/prefs", "**/api/secrets*", "**/api/quota*"} {
		routePath := pat
		if err := page.Route(routePath, func(route playwright.Route) {
			if routePath == "**/api/volumes/user*" && route.Request().Method() == "POST" {
				raw, _ := route.Request().PostData()
				_ = json.Unmarshal([]byte(raw), &gotBody)
				_ = route.Fulfill(playwright.RouteFulfillOptions{
					Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"success":true}`),
					Headers: map[string]string{"Content-Type": "application/json"},
				})
				return
			}
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"volumes":[],"prefs":{},"secrets":[]}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/#/system/volumes", playwright.PageGotoOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := page.Locator("#v2-vl-create").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("打开建卷对话框: %v", err)
	}
	if _, err := page.Locator("#v2-vc-type").SelectOption(playwright.SelectOptionValues{Values: &[]string{"webdav"}}); err != nil {
		t.Fatalf("选择 webdav: %v", err)
	}
	if err := waitLoc(page, "#v2-vc-cache-field", playwright.WaitForSelectorStateVisible, 6000); err != nil {
		t.Fatalf("远程卷应显示缓存池下拉: %v", err)
	}
	// 等池选项异步加载完成。
	if werr := waitEval(page, `() => Array.from(document.getElementById('v2-vc-cache-pool').options).some((o) => o.value === 'p2')`); werr != nil {
		t.Fatalf("缓存池选项未加载: %v", werr)
	}
	if err := page.Locator("#v2-vc-name").Fill("e2ecache"); err != nil {
		t.Fatalf("填名称: %v", err)
	}
	if err := page.Locator("#v2-vc-f-url").Fill("https://example.com/dav"); err != nil {
		t.Fatalf("填 url: %v", err)
	}
	if _, err := page.Locator("#v2-vc-cache-pool").SelectOption(playwright.SelectOptionValues{Values: &[]string{"p2"}}); err != nil {
		t.Fatalf("选缓存池: %v", err)
	}
	if err := page.Locator("[data-vc=ok]").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("点创建: %v", err)
	}
	if err := waitEval(page, `() => !document.getElementById('v2-vc-name')`); err != nil {
		t.Fatalf("创建成功应关闭对话框: %v", err)
	}
	cache, _ := gotBody["extra"].(map[string]any)["cache"].(map[string]any)
	if cache == nil || cache["pool"] != "p2" {
		t.Fatalf("POST body 缺嵌套 extra.cache.pool=p2: %#v", gotBody)
	}
	// 封装卷隐藏缓存池字段。
	if err := page.Locator("#v2-vl-create").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("再次打开建卷对话框: %v", err)
	}
	if _, err := page.Locator("#v2-vc-type").SelectOption(playwright.SelectOptionValues{Values: &[]string{"secretdata"}}); err != nil {
		t.Fatalf("选择 secretdata: %v", err)
	}
	if werr := waitEval(page, `() => { const f = document.getElementById('v2-vc-cache-field'); return !f || f.hidden; }`); werr != nil {
		t.Fatalf("封装卷应隐藏缓存池字段: %v", werr)
	}
}

// TestV2_DeleteSendsExplicitVolume 锁行删除必须带明确卷（?volume=行所在卷）。
func TestV2_DeleteSendsExplicitVolume(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	var deleteURL string
	for pat, body := range map[string]string{
		"**/api/volumes":      `{"volumes":[{"name":"enc1","type":"webdav","state":"healthy"}]}`,
		"**/api/volumes/user": `{"volumes":[]}`,
		"**/api/files?*":      `{"files":[{"name":"a.txt","size":1,"is_dir":false,"checksum":"abc","volume":"enc1"}],"total":1}`,
		"**/api/ui/prefs":     `{"prefs":{}}`,
		"**/api/quota":        `{}`,
		"**/api/trash":        `{"entries":[],"total":0}`,
	} {
		respBody := body
		if err := page.Route(pat, func(route playwright.Route) {
			if strings.HasPrefix(route.Request().URL(), baseURL+"/delete") {
				deleteURL = route.Request().URL()
				_ = route.Fulfill(playwright.RouteFulfillOptions{
					Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"success":true}`),
					Headers: map[string]string{"Content-Type": "application/json"},
				})
				return
			}
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(respBody),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}
	if err := page.Route("**/delete?*", func(route playwright.Route) {
		deleteURL = route.Request().URL()
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"success":true}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route delete: %v", err)
	}

	if _, err := page.Goto(baseURL+"/ui/v2/#/files", playwright.PageGotoOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("导航 files: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr", playwright.WaitForSelectorStateVisible, 10000); err != nil {
		t.Fatalf("文件行未渲染: %v", err)
	}
	if err := page.Locator("#v2-file-body tr").First().Locator("button:has-text(\"删除\")").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("点删除: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("确认框未出现: %v", err)
	}
	if err := page.Locator("#v2-confirm [data-act=ok]").Click(playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("确认删除: %v", err)
	}
	if werr := waitEval(page, `() => true`); werr != nil {
		t.Fatalf("wait: %v", werr)
	}
	// 等删除请求发出。
	for i := 0; i < 50 && deleteURL == ""; i++ {
		if _, err := page.Evaluate(`() => new Promise(r => setTimeout(r, 50))`, nil); err != nil {
			t.Fatalf("wait delete: %v", err)
		}
	}
	u, perr := url.Parse(deleteURL)
	if perr != nil || deleteURL == "" {
		t.Fatalf("未捕获删除请求 URL=%q: %v", deleteURL, perr)
	}
	if u.Query().Get("volume") != "enc1" {
		t.Fatalf("删除请求必须携带显式卷 volume=enc1，实际 URL=%s", deleteURL)
	}
}
