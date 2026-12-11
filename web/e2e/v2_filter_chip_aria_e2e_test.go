// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_filter_chip_aria_e2e_test.go —— 筛选 chip 必须给整句 aria-label（数字不能光秃秃念出来）。
//
// 缺陷背景（2026-12-07，人工使用体验 / 无障碍）：chip 内容是「全部 12+」，读屏把数字当按钮名的一部分念，
// 用户听不出这是任务数还是页码，也不知道 `+` 是什么意思。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_FilterChipHasReadableLabel(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	task := `{"id":"t1","url":"http://example.com/a.bin","filename":"a.bin","status":"running",` +
		`"volume":"main","updated_at":"2026-01-01T00:00:00Z","total_size":1}`
	tasksBody := `{"items":[` + task + `],"tasks":[` + task + `],"total":1,"offset":0,"limit":50}`
	for _, pat := range []string{"**/api/cloud/tasks?*", "**/api/cloud/tasks"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(tasksBody),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user", "**/api/ui/prefs", "**/api/stats"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"volumes":[],"prefs":{},"stats":{}}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/#/transfer", playwright.PageGotoOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-tasks tr:not([data-loading])", playwright.WaitForSelectorStateVisible, 10000); err != nil {
		t.Fatalf("任务行未渲染: %v", err)
	}
	// 四个 chip 的 aria-label 都必须说明「是任务数」。
	for _, id := range []string{"#v2-tf-all-chip", "#v2-tf-running-chip", "#v2-tf-failed-chip", "#v2-tf-completed-chip"} {
		lbl, err := page.Locator(id).GetAttribute("aria-label")
		if err != nil {
			t.Fatalf("读 %s aria-label: %v", id, err)
		}
		if !strings.Contains(lbl, "个任务") {
			t.Fatalf("%s 的 aria-label 应说明是任务数，实际 %q", id, lbl)
		}
		if !strings.Contains(lbl, "：") {
			t.Fatalf("%s 的 aria-label 应含「名称：数量」结构，实际 %q", id, lbl)
		}
	}
}
