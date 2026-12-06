// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_batch_delete_progress_e2e_test.go —— 批量删除目录时对话框保持打开并显示进度（真实浏览器）。
//
// 缺陷背景（2026-12-05）：目录必须逐个 /rmdir，50 个目录 = 50 次串行请求；但 onOk 不返回 Promise
// ⇒ 对话框立刻关闭，之后长时间无反馈（用户以为没生效会再点一次）。

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

// TestV2_BatchDeleteShowsProgressInDialog 锁「点确定后对话框不立即关闭、且显示第 N 项进度」。
func TestV2_BatchDeleteShowsProgressInDialog(t *testing.T) {
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	// 3 个目录 ⇒ 3 次串行 rmdir（每次挂 150ms，留出观察窗口）。
	dirsBody := `{"files":[` +
		`{"name":"d1","size":0,"is_dir":true},` +
		`{"name":"d2","size":0,"is_dir":true},` +
		`{"name":"d3","size":0,"is_dir":true}],"total":3}`
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(dirsBody),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	var rmdirCalls int32
	if err := page.Route("**/rmdir?*", func(route playwright.Route) {
		atomic.AddInt32(&rmdirCalls, 1)
		_, _ = page.Evaluate(`() => new Promise(r => setTimeout(r, 150))`, nil)
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"success":true}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route rmdir: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"volumes":[{"name":"demo","type":"local","state":"healthy"}]}`),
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
	// 全选（3 个目录）⇒ 批量删除。
	if err := page.Locator("#v2-select-all").Check(); err != nil {
		t.Fatalf("全选: %v", err)
	}
	if err := page.Locator("#v2-batch-delete").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点批量删除: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("确认框未出现: %v", err)
	}
	if err := page.Locator("#v2-confirm [data-act=ok]").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(5000)}); err != nil {
		t.Fatalf("点确定: %v", err)
	}
	// 关键断言：删除进行中对话框**仍然可见**，且消息里出现「删除中 N/3」。
	seen := ""
	deadline := 0
	for atomic.LoadInt32(&rmdirCalls) < 3 && deadline < 120 {
		// **必须同时断言对话框可见**：`#v2-confirm-msg` 即使对话框已关闭仍在 DOM 里，
		// 只读 textContent 会让「对话框提前关闭」的变异也通过。
		vis, _ := page.Locator("#v2-confirm").IsVisible()
		txt, err := page.Locator("#v2-confirm-msg").TextContent(playwright.LocatorTextContentOptions{Timeout: playwright.Float(200)})
		if vis && err == nil && strings.Contains(txt, "删除中") {
			seen = txt
		}
		_, _ = page.Evaluate(`() => new Promise(r => requestAnimationFrame(() => setTimeout(r, 50)))`, nil)
		deadline++
	}
	if seen == "" {
		t.Fatalf("批量删除期间对话框未显示进度（期望「删除中 N/3」），实际 rmdir 调用 %d 次", atomic.LoadInt32(&rmdirCalls))
	}
	if !strings.Contains(seen, "/3") {
		t.Fatalf("进度应带总数（N/3），实际 %q", seen)
	}
	if n := atomic.LoadInt32(&rmdirCalls); n != 3 {
		t.Fatalf("3 个目录应逐个 rmdir 三次，实际 %s 次", fmt.Sprint(n))
	}
}
