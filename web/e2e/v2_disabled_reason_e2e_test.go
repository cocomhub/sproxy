// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_disabled_reason_e2e_test.go —— 批量按钮置灰时必须说明原因。
//
// 缺陷背景（2026-12-07，人工使用体验）：此前只把按钮置灰，用户勾了任务后按钮仍不可点、
// 也不知道为什么（"我明明选了"）。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_BatchButtonsExplainWhyDisabled(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	// 两个任务：一个进行中（只能取消）、一个已完成（既不能取消也不能重试）。
	taskA := `{"id":"a","url":"http://example.com/a.bin","filename":"a.bin","status":"downloading",` +
		`"volume":"main","updated_at":"2026-01-01T00:00:00Z","total_size":100}`
	taskB := `{"id":"b","url":"http://example.com/b.bin","filename":"b.bin","status":"completed",` +
		`"volume":"main","updated_at":"2026-01-01T00:00:00Z","total_size":100}`
	tasksBody := `{"items":[` + taskA + `,` + taskB + `],"tasks":[` + taskA + `,` + taskB + `],"total":2,"offset":0,"limit":50}`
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
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user", "**/api/ui/prefs", "**/api/stats", "**/api/issues**"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"volumes":[],"prefs":{},"stats":{},"items":[],"total":0}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL+"/ui/v2/#/transfer", playwright.PageGotoOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-tasks tr input.cb", playwright.WaitForSelectorStateVisible, 10000); err != nil {
		t.Fatalf("任务勾选框未渲染: %v", err)
	}
	// ① 未选中 ⇒ 两个按钮都禁用，且说明「先勾选任务」。
	for _, id := range []string{"#v2-cs-tasks-retry", "#v2-cs-tasks-cancel"} {
		title, err := page.Locator(id).GetAttribute("title")
		if err != nil {
			t.Fatalf("读 %s title: %v", id, err)
		}
		if !strings.Contains(title, "先勾选任务") {
			t.Fatalf("%s 未选中时 title 应说明先勾选任务，实际 %q", id, title)
		}
	}
	// ② 只勾选「已完成」的任务 ⇒ 重试/取消都不可点，且说明原因（不是"先勾选"）。
	if err := page.Locator("#v2-cs-tasks tr:not([data-loading])", playwright.PageLocatorOptions{HasText: "b.bin"}).
		Locator("input.cb").Check(playwright.LocatorCheckOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("勾选已完成任务: %v", err)
	}
	retryTitle, err := page.Locator("#v2-cs-tasks-retry").GetAttribute("title")
	if err != nil {
		t.Fatalf("读重试 title: %v", err)
	}
	if !strings.Contains(retryTitle, "失败") {
		t.Fatalf("选了已完成任务时，重试禁用原因应说明「没有失败/已取消」，实际 %q", retryTitle)
	}
	// ③ 勾选「进行中」任务 ⇒ 取消可选（title 清空）。
	if err := page.Locator("#v2-cs-tasks tr:not([data-loading])", playwright.PageLocatorOptions{HasText: "a.bin"}).
		Locator("input.cb").Check(playwright.LocatorCheckOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("勾选进行中任务: %v", err)
	}
	if dis, err := page.Locator("#v2-cs-tasks-cancel").IsDisabled(); err != nil || dis {
		t.Fatalf("有进行中任务时取消按钮应可用（err=%v）", err)
	}
}
