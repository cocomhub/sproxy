// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// versions_truncated_e2e_test.go —— 版本列表「被截断」必须显式提示（2026-12-04 审计）。
//
// 缺陷：`GET /api/versions` 此前整表返回、既不限流也不标注；现在服务端按 `limit` 截页，
// 若 UI 不提示，用户会以为「历史只有这些」，从而找不到要回滚的那一版。
//
// 判据：真实入口（文件检查器 → 版本页签）+ route mock 返回 `truncated: true`
// ⇒ 列表出现提示节点 `[data-v2=ver-truncated]`，且版本条目照常渲染。

import (
	"testing"

	"github.com/mxschmitt/playwright-go"
)

const e2eVersionsTruncatedBody = `{"versions":[
 {"version_id":1700000000001,"size":1024,"created_at":"2026-12-04T10:00:00Z","checksum":"aa"},
 {"version_id":1700000000000,"size":2048,"created_at":"2026-12-04T09:00:00Z","checksum":"bb"}],
 "total":137,"offset":0,"limit":2,"truncated":true}`

// TestVersionsPanel_TruncatedIsSurfaced 版本页签在截断时给出提示，且条目仍正常渲染。
func TestVersionsPanel_TruncatedIsSurfaced(t *testing.T) {
	// sproxy:serial: Playwright 浏览器 fixture 共享页面/路由拦截状态，串行更稳。
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	// 列表与被测端点都 mock：本用例只关心「版本页签的截断提示」。
	cacheE2EJSONRoute(t, page, "**/api/files?*", `{"files":[{"name":"v2demo","size":10,"checksum":"ab","mod_time":1764000000,"is_dir":false}],"total":1,"offset":0,"limit":100}`)
	cacheE2EJSONRoute(t, page, "**/api/versions?*", e2eVersionsTruncatedBody)

	if _, err := page.Goto(baseURL+"/ui/v2/", playwright.PageGotoOptions{Timeout: playwright.Float(10000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name=v2demo]", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("等待文件列表: %v", err)
	}
	if err := page.Locator("#v2-file-body tr[data-name=v2demo] [data-action=detail]").Click(); err != nil {
		t.Fatalf("打开详情: %v", err)
	}
	if err := waitLoc(page, "#v2-drawer.show", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("检查器未打开: %v", err)
	}
	if err := page.Locator("[data-drtab=ver]").Click(); err != nil {
		t.Fatalf("切换到版本页签: %v", err)
	}
	if err := waitLoc(page, "[data-v2=ver-truncated]", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("截断提示未出现: %v", err)
	}
	text, err := page.Locator("[data-v2=ver-truncated]").TextContent()
	if err != nil {
		t.Fatalf("读取提示: %v", err)
	}
	if !containsAny(text, []string{"仅显示最近一批历史版本"}) {
		t.Fatalf("提示文案不符: %q", text)
	}
	// 条目照常渲染（提示不得取代数据）。
	if err := waitLoc(page, "#v2-ver-list .ver-row", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("版本条目未渲染: %v", err)
	}
}
