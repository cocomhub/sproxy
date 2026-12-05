// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// issues_e2e_test.go Playwright e2e：「待处理事项」tab（用户裁定 2026-11-10：
// 启动发现的残留数据/失败必须能在 Web UI 上被人工看到并处置）。
//
// 断言口径（与既有 credentials/sync/mesh 面板 e2e 一致）：真浏览器 + 真实服务端，
// 锁定「tab 可切换 + 面板渲染 + **确实发起了对应 API 请求**（端点可达、未 404）」。
// 测试服务可能因鉴权返回非 200（面板显示错误占位），这不影响本用例要锁的契约。

import (
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/issuesapi"

	"github.com/mxschmitt/playwright-go"
)

// openIssuesTab 打开 UI 并切到「待处理事项」tab。
func openIssuesTab(t *testing.T, page playwright.Page) {
	t.Helper()
	// sproxy:serial: Playwright 真浏览器 + 真实服务端，独占浏览器/端口资源，不可并行
	if err := page.Locator("#stats-btn").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("click stats-btn: %v", err)
	}
	if err := page.Locator("#issues-tab").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("click issues-tab: %v", err)
	}
}

// TestStatsPanel_IssuesTab 待处理事项 tab：切换 → 面板渲染（非空）+ 发起 GET /api/issues。
func TestStatsPanel_IssuesTab(t *testing.T) {
	// sproxy:serial: 同上（真浏览器 + 真实服务端，独占资源）
	baseURL, _, cleanup := testServer(t)
	defer cleanup()

	page, stop := pageFixture(t)
	defer stop()

	if _, err := page.Goto(baseURL+"/ui/", playwright.PageGotoOptions{Timeout: playwright.Float(10000)}); err != nil {
		t.Fatalf("goto: %v", err)
	}
	// tab 切换应触发列表请求（无论响应状态：端点必须存在且被调用）。
	resp, err := page.ExpectResponse("**/api/issues*", func() error {
		openIssuesTab(t, page)
		return nil
	}, playwright.PageExpectResponseOptions{Timeout: playwright.Float(15000)})
	if err != nil {
		t.Fatalf("切换 tab 未发起 /api/issues 请求: %v", err)
	}
	if resp.Status() == 404 {
		t.Fatalf("/api/issues 未注册（404）")
	}
	if werr := waitLoc(page, "#issues-panel", playwright.WaitForSelectorStateVisible, 8000); werr != nil {
		t.Fatalf("issues-panel 未显示: %v", werr)
	}
	if vis, _ := page.Locator("#issues-panel").IsVisible(); !vis {
		t.Fatal("待处理事项 tab 切换后面板应可见")
	}
	// 面板必须**渲染出内容**（成功时为汇总+筛选+列表；鉴权失败时为错误提示）——
	// 空面板说明渲染路径没跑（这正是本用例要防的回归）。
	txt, terr := page.Locator("#issues-panel").InnerText()
	if terr != nil {
		t.Fatalf("读取面板文本: %v", terr)
	}
	if strings.TrimSpace(txt) == "" {
		t.Fatal("面板渲染为空（渲染路径未执行）")
	}
}

// TestIssuesTab_ScanRequest 点击「立即审查存储」→ 发起 POST /api/issues/scan。
//
// 说明：若测试服务的鉴权让面板只渲染错误占位（无按钮），本用例改为直接断言**端点存在**
// （非 404）——端点可达是本用例要锁的契约；按钮渲染由 TestStatsPanel_IssuesTab 覆盖。
func TestIssuesTab_ScanRequest(t *testing.T) {
	// sproxy:serial: 同上（真浏览器 + 真实服务端，独占资源）
	// 用带 Handlers 的变体**注入事项中枢**：默认装配没有 IssueCenter，接口会返回
	// 「待处理事项未装配」(503)，于是面板只渲染一行错误文本、按钮根本不存在。
	// 此前这里用 t.Skip 兜过（实测每跑必 SKIP）—— 即该用例长期是**空跑**。
	baseURL, h, _, cleanup := testServerCfgWithHandlers(t, nil)
	defer cleanup()
	center := issuesapi.NewIssueCenter("") // 空路径 ⇒ 内存账本
	h.SetIssueCenter(center, nil)
	if center.Manager() == nil {
		t.Fatalf("事项 Manager 未构造")
	}

	page, stop := pageFixture(t)
	defer stop()

	if _, err := page.Goto(baseURL+"/ui/", playwright.PageGotoOptions{Timeout: playwright.Float(10000)}); err != nil {
		t.Fatalf("goto: %v", err)
	}
	openIssuesTab(t, page)
	if err := waitLoc(page, "#issues-panel", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("issues-panel 未显示: %v", err)
	}
	btn := page.Locator("#issues-scan-btn")
	if n, _ := btn.Count(); n == 0 {
		// 已注入中枢仍无按钮 ⇒ 是真缺陷（渲染回归），必须红。
		pane, _ := page.Locator("#issues-panel").TextContent()
		t.Fatalf("已注入事项中枢但「立即审查存储」按钮未渲染（面板内容：%q）", pane)
	}
	resp, err := page.ExpectResponse("**/api/issues/scan", func() error {
		return btn.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(8000)})
	}, playwright.PageExpectResponseOptions{Timeout: playwright.Float(15000)})
	if err != nil {
		t.Fatalf("未发出 /api/issues/scan 请求: %v", err)
	}
	if resp.Status() == 404 {
		t.Fatalf("/api/issues/scan 未注册（404）")
	}
}
