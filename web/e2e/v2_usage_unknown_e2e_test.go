// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_usage_unknown_e2e_test.go —— 没有用量来源的卷在**两处卷表**都必须显示「未知」。
//
// 缺陷背景（2026-12-07，人工使用体验）：控制台概览卷表忽略 `usage_known=false` ⇒ 显示「0 B」（读作空卷），
// 而卷面板同一数据写的是「未知」—— 同一数据两种呈现，其中一种是误导。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_UnknownUsageShowsUnknownInConsole(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	vols := `{"volumes":[{"name":"noinfo","type":"local","mode":"rw","capacity":0,"usage":0,` +
		`"usage_known":false,"state":"healthy"}]}`
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user"} {
		body := vols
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
	for _, pat := range []string{"**/api/ui/prefs", "**/api/stats", "**/api/secrets*"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"prefs":{},"stats":{},"secrets":[]}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	// ① 控制台概览卷表。
	if _, err := page.Goto(baseURL+"/ui/v2/#/console", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-volumes tr", playwright.WaitForSelectorStateVisible, 10000); err != nil {
		t.Fatalf("控制台卷表未渲染: %v", err)
	}
	rowText, err := page.Locator("#v2-cs-volumes tr").First().TextContent()
	if err != nil {
		t.Fatalf("读控制台卷行: %v", err)
	}
	if strings.Contains(rowText, "0 B") {
		t.Fatalf("未知用量被显示成「0 B」（读作空卷）: %q", rowText)
	}
	if !strings.Contains(rowText, "未知") {
		t.Fatalf("未知用量应显示「未知」: %q", rowText)
	}

	// ② 卷面板（同一个卷，同一判据）。
	if _, gerr := page.Goto(baseURL+"/ui/v2/#/console/volumes", playwright.PageGotoOptions{Timeout: playwright.Float(15000)}); gerr != nil {
		t.Fatalf("导航(卷面板): %v", gerr)
	}
	if werr := waitLoc(page, "#v2-vl-body tr", playwright.WaitForSelectorStateVisible, 10000); werr != nil {
		t.Fatalf("卷面板未渲染: %v", werr)
	}
	panelText, terr := page.Locator("#v2-vl-body tr").First().TextContent()
	if terr != nil {
		t.Fatalf("读卷面板行: %v", terr)
	}
	if !strings.Contains(panelText, "未知") {
		t.Fatalf("卷面板也应显示「未知」: %q", panelText)
	}
}
