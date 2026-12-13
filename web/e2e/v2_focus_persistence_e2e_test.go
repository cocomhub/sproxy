// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_focus_persistence_e2e_test.go —— 表重渲染 / 轮询后焦点必须落在原控件的同一位置；
// 预览里的媒体控件自己吃方向键（2026-12-13 浏览器实测）。
//
// 缺陷：
//  1. 传输页 5s 轮询重渲染 ⇒ 焦点由行内「详情」按钮降级成整行（TR）；
//  2. 文件页点「刷新」⇒ 焦点掉到 <body>；
//  3. 预览聚焦 <video> 按 ←/→ ⇒ 被「上一张/下一张」抢走，直接换文件。

import (
	"net/http"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_FilesRefreshKeepsRowButtonFocus(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK),
			Body: playwright.String(`{"files":[
				{"name":"a.txt","size":1,"checksum":"c1","mod_time":"2026-12-01T00:00:00Z","is_dir":false},
				{"name":"b.txt","size":2,"checksum":"c2","mod_time":"2026-12-01T00:00:00Z","is_dir":false},
				{"name":"c.txt","size":3,"checksum":"c3","mod_time":"2026-12-01T00:00:00Z","is_dir":false}],
				"total":3,"subdir":"","volume":"default"}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	if err := page.Route("**/api/volumes", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusOK),
			Body:    playwright.String(`{"volumes":[{"name":"default","type":"local","ok":true}],"total":1}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route volumes: %v", err)
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("打开文件页: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name=\"b.txt\"] button", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("文件行未渲染: %v", err)
	}
	// 聚焦 b.txt 行的「详情」按钮，然后触发一次**程序化**重载（整表重建）。
	// 注意：用鼠标真点刷新按钮时，浏览器会先把焦点移到那个按钮上 —— 那时焦点变化是**用户自己
	// 造成的**（合理）。这里锁的是「重载不是由焦点移动触发」的路径（清缓存/轮询/快捷键等）。
	if err := page.Locator("#v2-file-body tr[data-name=\"b.txt\"] button").First().Focus(); err != nil {
		t.Fatalf("聚焦详情按钮: %v", err)
	}
	if _, err := page.Evaluate(`() => { document.getElementById('v2-refresh').click(); return true; }`, nil); err != nil {
		t.Fatalf("触发重载: %v", err)
	}
	if werr := waitEval(page, `() => {
		const ae = document.activeElement;
		if (!ae || ae === document.body) { return false; }
		const row = ae.closest && ae.closest('tr[data-name]');
		return !!row && row.getAttribute('data-name') === 'b.txt' && ae.tagName === 'BUTTON';
	}`); werr != nil {
		m, _ := page.Evaluate(`() => { const ae = document.activeElement;
			const row = ae && ae.closest ? ae.closest('tr[data-name]') : null;
			return { tag: ae && ae.tagName, text: ae && (ae.textContent || '').trim().slice(0, 8),
				row: row ? row.getAttribute('data-name') : null }; }`, nil)
		t.Fatalf("刷新后焦点应回到 b.txt 的「详情」按钮（实际 %v）: %v", m, werr)
	}
}

func TestV2_TaskPollKeepsRowButtonFocus(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	tasksBody := `{"tasks":[{"id":"t-1","url":"https://example.com/a.bin","filename":"a.bin","status":"downloading",
		"total_size":100,"downloaded":10,"created_at":"2026-12-11T22:11:20Z","updated_at":"2026-12-11T22:11:21Z"},
		{"id":"t-2","url":"https://example.com/b.bin","filename":"b.bin","status":"downloading",
		"total_size":100,"downloaded":20,"created_at":"2026-12-11T22:11:20Z","updated_at":"2026-12-11T22:11:21Z"}],
		"total":2,"page":1}`
	if err := page.Route("**/api/cloud/tasks?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(tasksBody),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route tasks: %v", err)
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/transfer"); err != nil {
		t.Fatalf("打开传输页: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-tasks tr[data-task-id=\"t-2\"] [data-task-detail]", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("任务行未渲染: %v", err)
	}
	// 聚焦 t-2 的「详情」，装 MutationObserver 计数重渲染，再手动触发一次（等价轮询 tick）。
	if err := page.Locator("#v2-cs-tasks tr[data-task-id=\"t-2\"] [data-task-detail]").Focus(); err != nil {
		t.Fatalf("聚焦详情: %v", err)
	}
	if _, err := page.Evaluate(`() => {
		window.__renders = 0;
		const tb = document.getElementById('v2-cs-tasks');
		new MutationObserver(() => { window.__renders += 1; }).observe(tb, { childList: true });
		window.v2console.loadTasks();
		return true;
	}`, nil); err != nil {
		t.Fatalf("触发重载: %v", err)
	}
	// 必须**真的重渲染过**才断言焦点（否则测试会因「什么都没发生」而假通过）。
	if werr := waitEval(page, `() => window.__renders > 0`); werr != nil {
		t.Fatalf("任务表未重渲染（观察器计数为 0）: %v", werr)
	}
	if werr := waitEval(page, `() => {
		const ae = document.activeElement;
		if (!ae || ae === document.body) { return false; }
		const row = ae.closest && ae.closest('tr[data-task-id]');
		return !!row && row.getAttribute('data-task-id') === 't-2' &&
			!!ae.closest('[data-task-detail]') && ae.tagName === 'BUTTON';
	}`); werr != nil {
		m, _ := page.Evaluate(`() => { const ae = document.activeElement;
			const row = ae && ae.closest ? ae.closest('tr[data-task-id]') : null;
			return { tag: ae && ae.tagName, row: row ? row.getAttribute('data-task-id') : null,
				renders: window.__renders }; }`, nil)
		t.Fatalf("重渲染后焦点应仍是 t-2 的「详情」按钮（实际 %v）: %v", m, werr)
	}
}

func TestV2_PreviewVideoKeepsArrowKeys(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	// 两个 mp4：预览打开后按 ← 若被抢走就会切到 a.mp4（header 变化），这是可观测的失败信号。
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK),
			Body: playwright.String(`{"files":[
				{"name":"a.mp4","size":1,"checksum":"c1","mod_time":"2026-12-01T00:00:00Z","is_dir":false},
				{"name":"b.mp4","size":1,"checksum":"c2","mod_time":"2026-12-01T00:00:00Z","is_dir":false}],
				"total":2,"subdir":"","volume":"default"}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	if err := page.Route("**/api/volumes", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusOK),
			Body:    playwright.String(`{"volumes":[{"name":"default","type":"local","ok":true}],"total":1}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route volumes: %v", err)
	}
	// 预览要签名 URL：/api/urlsig 或 /download 都给个空 200（video 元素仍会显示，方向键语义不变）。
	for _, pat := range []string{"**/api/ui/urlsig**", "**/download?**"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{Status: playwright.Int(http.StatusOK), Body: playwright.String("")})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("打开文件页: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name=\"b.mp4\"] td.name a", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("文件行未渲染: %v", err)
	}
	if err := page.Locator("#v2-file-body tr[data-name=\"b.mp4\"] td.name a").Click(); err != nil {
		t.Fatalf("打开预览: %v", err)
	}
	if err := waitLoc(page, "#v2-pv-video", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("视频预览未出现: %v", err)
	}
	if err := page.Locator("#v2-pv-video").Focus(); err != nil {
		t.Fatalf("聚焦视频: %v", err)
	}
	headerBefore, _ := page.Locator("#v2-preview header").TextContent()
	if err := page.Keyboard().Press("ArrowLeft"); err != nil {
		t.Fatalf("按 ←: %v", err)
	}
	if werr := waitEval(page, `() => document.activeElement && document.activeElement.tagName === 'VIDEO'`); werr != nil {
		t.Fatalf("聚焦视频时按 ← 不得把焦点踢走（预览抢了方向键）: %v", werr)
	}
	if h, err := page.Locator("#v2-preview header").TextContent(); err == nil && h != headerBefore {
		t.Fatalf("聚焦视频时按 ← 不得切换文件：header 由 %q 变成 %q", headerBefore, h)
	}
}
