// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_inspector_unsaved_e2e_test.go —— 文件检查器：有未保存的 Meta 修改时，关闭要先确认。
//
// 缺陷背景（2026-12-07，人工使用体验）：Meta 编辑框是内存态，改完没保存就按 Esc / 点关闭，
// 抽屉直接关、修改静默丢失（`metaEdits` 此前只防异步回填覆盖，没用于离开提示）。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_InspectorWarnsOnUnsavedMeta(t *testing.T) {
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	body := `{"files":[{"name":"a.mp4","size":1,"is_dir":false,"mod_time":1700000000,"checksum":"c1"}],"total":1}`
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	// 检查器会拉 meta / 版本 / 分享；给统一的最小响应。
	for _, pat := range []string{"**/api/files/meta*", "**/api/versions*", "**/api/shares*", "**/api/volumes", "**/api/volumes/user"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"meta":{},"versions":[],"shares":[],"volumes":[],"extra":{},"stored":{}}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := page.Locator(".nav[data-route=files]").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("进入文件页: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("文件行未渲染: %v", err)
	}
	if err := page.Locator("#v2-file-body tr").First().Locator("button[data-action=detail]").Click(
		playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("打开详情: %v", err)
	}
	if err := waitLoc(page, "#v2-drawer", playwright.WaitForSelectorStateVisible, 6000); err != nil {
		t.Fatalf("检查器未打开: %v", err)
	}
	// 打开 Meta 分区并改内容（制造未保存修改）。
	if err := page.Locator("[data-drtab=meta]").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("切到 Meta: %v", err)
	}
	if err := waitLoc(page, "#v2-meta-edit", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("Meta 编辑器未出现: %v", err)
	}
	if err := page.Locator("#v2-meta-edit").Fill(`{"code":"EDITED"}`); err != nil {
		t.Fatalf("改 Meta: %v", err)
	}
	// Esc 关闭 ⇒ 必须先弹确认。
	if err := page.Keyboard().Press("Escape"); err != nil {
		t.Fatalf("Esc: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("有未保存 Meta 修改时关闭应先确认: %v", err)
	}
	// 取消 ⇒ 抽屉仍在、编辑内容保留。
	if err := page.Locator("#v2-confirm [data-act=cancel]").Click(
		playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("取消: %v", err)
	}
	if err := waitLoc(page, "#v2-drawer", playwright.WaitForSelectorStateVisible, 3000); err != nil {
		t.Fatalf("取消后抽屉应仍打开: %v", err)
	}
	if v, _ := page.Locator("#v2-meta-edit").InputValue(); !strings.Contains(v, "EDITED") {
		t.Fatalf("取消后编辑内容应保留，实际 %q", v)
	}
}
