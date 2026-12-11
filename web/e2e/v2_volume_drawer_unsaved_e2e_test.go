// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_volume_drawer_unsaved_e2e_test.go —— 卷详情抽屉：有未保存的规则修改时，关闭要先确认。
//
// 缺陷背景（2026-12-07，人工使用体验）：规则编辑是内存态，用户敲了几条规则后按 Esc / 点遮罩，
// 抽屉直接关掉、修改**静默丢失**（既没保存也没提示）。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_VolumeDrawerWarnsOnUnsavedRules(t *testing.T) {
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	volsBody := `{"volumes":[{"name":"demo","type":"local","mode":"rw","capacity":0,"used":0,"usage_known":true,"state":"healthy"}]}`
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user"} {
		body := volsBody
		if pat == "**/api/volumes/user" {
			body = `{"volumes":[]}`
		}
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}
	// 详情：带一个可编辑的分块规则分区。
	detailBody := `{"name":"demo","type":"local","mode":"rw","settings":[
	  {"key":"block_policy","label":"分块策略","read_only":false,"value":{"rules":[{"path_regex":".*","min_size":"","max_size":"","mode":"single","priority":0}]}}]}`
	if err := page.Route("**/api/volumes/demo/detail", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(detailBody),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route detail: %v", err)
	}

	cacheE2EOpenConsoleSection(t, page, baseURL, "volumes")
	if err := waitLoc(page, "#v2-vl-body tr:not([data-loading])", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("卷表未渲染: %v", err)
	}
	if err := page.Locator("#v2-vl-body tr:not([data-loading])").First().Locator("[data-action=detail]").Click(
		playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("打开详情: %v", err)
	}
	if err := waitLoc(page, "#v2-vdrawer", playwright.WaitForSelectorStateVisible, 6000); err != nil {
		t.Fatalf("抽屉未打开: %v", err)
	}
	// 改一条规则（输入框在规则表里，用 aria-label 定位「优先级」）。
	in := page.Locator("#v2-vd-rule-body input[aria-label='优先级']").First()
	if err := in.Fill("7"); err != nil {
		t.Fatalf("修改规则: %v", err)
	}
	// 按 Esc 关闭 ⇒ 必须先弹确认（不能静默丢弃）。
	if err := page.Keyboard().Press("Escape"); err != nil {
		t.Fatalf("Esc: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("有未保存修改时关闭抽屉应先确认: %v", err)
	}
	// 取消 ⇒ 抽屉仍在、输入保留。
	if err := page.Locator("#v2-confirm [data-act=cancel]").Click(
		playwright.LocatorClickOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("取消: %v", err)
	}
	if err := waitLoc(page, "#v2-vdrawer", playwright.WaitForSelectorStateVisible, 3000); err != nil {
		t.Fatalf("取消后抽屉应仍然打开: %v", err)
	}
	if v, _ := in.InputValue(); v != "7" {
		t.Fatalf("取消后修改应保留，实际 %q", v)
	}
}
