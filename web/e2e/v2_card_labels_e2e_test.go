// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_card_labels_e2e_test.go —— 窄屏卡片化后每格都要有列名（真实浏览器几何/文案断言）。
//
// 缺陷背景（2026-12-05）：`cards-narrow` 表格在 ≤760px 变成卡片（thead 隐藏），列名完全靠
// `td[data-label]::before` 提供。缺 label 的列在手机上就是一串裸值（不知道「1.2 GiB」是容量还是用量）。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

// TestV2_NarrowCardsShowColumnLabels 锁「窄屏卡片里每个有 label 的格子都渲染出列名」。
func TestV2_NarrowCardsShowColumnLabels(t *testing.T) {
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	volsBody := `{"volumes":[{"name":"demo","type":"local","mode":"rw","capacity":536870912,"used":1024,"usage_known":true,"state":"healthy"}]}`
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

	// 先用**宽视口**进入卷分区（窄屏下侧栏 `.rail` 被隐藏、改走 `.mobile-nav`，
	// 那时 `.nav[data-route=console]` 不可见），进入后再缩窄触发卡片化。
	cacheE2EOpenConsoleSection(t, page, baseURL, "volumes")
	if err := page.SetViewportSize(720, 900); err != nil {
		t.Fatalf("设置窄视口: %v", err)
	}
	if err := waitLoc(page, "#v2-vl-body tr:not([data-loading])", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("卷行未渲染: %v", err)
	}

	raw, err := page.Evaluate(`() => {
		const tr = document.querySelector('#v2-vl-body tr');
		if (!tr) { return null; }
		const cells = Array.from(tr.querySelectorAll('td[data-label]'));
		return {
			labels: cells.map(td => td.getAttribute('data-label')),
			// 卡片化后 thead 必须隐藏（否则说明 CSS 没生效，断言无意义）。
			theadHidden: getComputedStyle(document.querySelector('#v2-vl-body').closest('table').querySelector('thead')).display === 'none',
			// 取自 CSS ::before 的真实渲染文本（不是读 DOM 属性）。
			firstBefore: cells.length ? getComputedStyle(cells[0], '::before').content : ''
		};
	}`, nil)
	if err != nil {
		t.Fatalf("读取卡片: %v", err)
	}
	m, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("卡片数据 = %v", raw)
	}
	if hidden, _ := m["theadHidden"].(bool); !hidden {
		t.Fatalf("窄屏下表头应隐藏（卡片模式）—— 否则本用例没测到卡片化")
	}
	labels, _ := m["labels"].([]any)
	if len(labels) < 5 {
		t.Fatalf("带列名的格子只有 %d 个，期望 ≥5（名称/类型/模式/容量/用量/状态）", len(labels))
	}
	if before, _ := m["firstBefore"].(string); before == "" || before == "none" || before == "normal" {
		t.Fatalf("首格 `::before` 没有渲染列名（content=%q）—— 手机上一串裸值", before)
	}
}
