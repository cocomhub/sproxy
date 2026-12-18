// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_files_saved_volume_reload_e2e_test.go —— 刷新后已保存卷的文件列表必须一致。
//
// 缺陷背景（2026-12-19 真机实测，19000 覆盖小文件到 2GB 场景时发现）：
// 页面刷新时 `init()` 先同步发起 `load()`（此时 `state.volume` 还是空串，列表按默认/聚合返回），
// 随后 `loadVolumes()` 异步把 localStorage 里的保存卷写回 `state.volume` 并更新卷选择框，
// 却不重载列表 ⇒ 页面标题/卷下拉显示「baidu3」，表格里却是 default 的文件；
// 用户误以为文件在错误卷/丢失，上传目标与可见列表也可能不一致。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_FilesReloadUsesSavedVolume(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	vols := `{"volumes":[{"name":"alpha","type":"local","mode":"rw","capacity":0,"usage":0,"usage_known":true,"state":"healthy"},` +
		`{"name":"beta","type":"local","mode":"rw","capacity":0,"usage":0,"usage_known":true,"state":"healthy"}]}`
	if err := page.Route("**/api/volumes", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(vols),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route volumes: %v", err)
	}
	if err := page.Route("**/api/volumes/user", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"volumes":[]}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route user volumes: %v", err)
	}
	if err := page.Route("**/api/ui/prefs", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"prefs":{}}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route prefs: %v", err)
	}
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		body := `{"files":[{"name":"alpha-only.txt","size":11,"is_dir":false,"mod_time":1700000000000000000,"checksum":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","volume":"alpha"}],"total":1}`
		if strings.Contains(route.Request().URL(), "volume=beta") {
			body = `{"files":[{"name":"beta-only.txt","size":10,"is_dir":false,"mod_time":1700000000000000000,"checksum":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","volume":"beta"}],"total":1}`
		}
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}

	if _, err := page.Goto(baseURL+"/ui/v2/#/files", playwright.PageGotoOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if _, err := page.Evaluate(`() => { try { localStorage.setItem('sproxy_v2_volume', 'beta'); } catch (e) {} }`); err != nil {
		t.Fatalf("写 localStorage: %v", err)
	}
	if _, err := page.Reload(playwright.PageReloadOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("刷新: %v", err)
	}
	if err := waitLoc(page, `#v2-file-body tr[data-name="beta-only.txt"]`, playwright.WaitForSelectorStateVisible, 8000); err != nil {
		body, _ := page.Locator("body").TextContent()
		t.Fatalf("刷新后应加载已保存卷 beta 的文件列表（当前页面文本片段：%s）: %v", body[:min(len(body), 200)], err)
	}
	vol, err := page.Locator("#v2-volume").InputValue()
	if err != nil || strings.TrimSpace(vol) != "beta" {
		t.Fatalf("卷选择框应为 beta，实际 %q（err=%v）", vol, err)
	}
	if n, _ := page.Locator(`#v2-file-body tr[data-name="alpha-only.txt"]`).Count(); n != 0 {
		t.Fatalf("beta 卷视图不得混入 alpha 文件（找到 %d 行 alpha-only）", n)
	}
}
