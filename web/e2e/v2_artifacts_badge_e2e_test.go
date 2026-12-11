// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_artifacts_badge_e2e_test.go —— 「产物已清理」必须在**列表行**可见（2026-12-11 实测缺口）。
//
// 产物按保留策略清理后记录仍在、状态仍显示「已完成」⇒ 列表里看不出内容已没；服务端 plan 只剩
// 「换链接重下」，但行上没有解释。用例：mock 一条 artifacts_removed 的任务，断言行内出现
// 「产物已清理」徽标（带说明 title），且动作只剩「换链接重下」。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_TaskRowMarksArtifactsRemoved(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	list := `{"tasks":[{"id":"tk-gone","filename":"gone.bin","status":"completed","total_size":10,"downloaded":10,` +
		`"artifacts_removed":true,"artifacts_removed_at":"2026-12-01T00:00:00Z",` +
		`"actions":[{"action":"retry_from_url","label":"换链接重下","hint":"需提供新的下载链接重新下载"}]}],` +
		`"total":1,"volume_counts":{}}`
	if err := page.Route("**/api/cloud/tasks?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(list),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route tasks: %v", err)
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/transfer"); err != nil {
		t.Fatalf("打开传输页: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-tasks tr[data-task-id]", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("任务行未渲染: %v", err)
	}
	if werr := waitEval(page, `() => {
		const row = document.querySelector('#v2-cs-tasks tr[data-task-id]');
		if (!row) { return false; }
		const badge = [...row.querySelectorAll('.pill')].find((p) => (p.textContent || '').trim().indexOf('产物已清理') >= 0);
		const labels = [...row.querySelectorAll('[data-plan-action]')].map((b) => (b.textContent || '').trim());
		return !!badge && (badge.title || '').indexOf('换链接重下') >= 0 &&
			labels.length === 1 && labels[0] === '换链接重下';
	}`); werr != nil {
		m, _ := page.Evaluate(`() => {
			const row = document.querySelector('#v2-cs-tasks tr[data-task-id]');
			return {
				pills: row ? [...row.querySelectorAll('.pill')].map((p) => p.textContent.trim()) : null,
				actions: row ? [...row.querySelectorAll('[data-plan-action]')].map((b) => b.textContent.trim()) : null,
			};
		}`, nil)
		t.Fatalf("产物已清理的任务行应有徽标且只留「换链接重下」（实际 %v）: %v", m, werr)
	}
}
