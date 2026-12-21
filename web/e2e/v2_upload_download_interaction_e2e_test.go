// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_upload_download_interaction_e2e_test.go —— 上传/下载交互优化回归。
//
// 覆盖（2026-12-21 审查发现）：
//  1. 小文件上传行的「取消」是死按钮（只有分块路径绑了监听）→ 点取消无反应；
//  2. 排队中的行点取消后轮到它仍会发请求；切换目录后排队的小文件落到新目录（用了实时视图而非捕获的目标目录）；
//  3. 下载按钮无「已开始下载」反馈、可连点触发重复下载。

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/mxschmitt/playwright-go"

	"github.com/cocomhub/sproxy/pkg/testutil"
)

// setupV2UploadTestPage 准备文件页（真实服务端 + 显式 default 卷 + 可选初始路径）。
func setupV2UploadTestPage(t *testing.T, baseURL, hash string) playwright.Page {
	t.Helper()
	page, stop := pageFixture(t)
	t.Cleanup(stop)
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	if err := page.Route("**/api/files?*", func(route playwright.Route) { _ = route.Continue() }); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"volumes":[{"name":"default","type":"local","ok":true}],"total":1}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}
	if err := page.AddInitScript(playwright.Script{Content: playwright.String(`() => {
		try { localStorage.setItem('sproxy_v2_volume', 'default'); } catch (e) {}
	}`)}); err != nil {
		t.Fatalf("AddInitScript: %v", err)
	}
	if _, err := page.Goto(baseURL + "/ui/v2/" + hash); err != nil {
		t.Fatalf("打开文件页: %v", err)
	}
	if err := waitEval(page, `() => {
		const v = document.getElementById('v2-volume');
		return !!v && v.value === 'default' && !!window.v2filesView;
	}`); err != nil {
		t.Fatalf("文件视图未初始化: %v", err)
	}
	return page
}

// installStateObservers 记录播报文本（#v2-live）与 toast 文本（#v2-toasts）。
func installStateObservers(t *testing.T, page playwright.Page) {
	t.Helper()
	if _, err := page.Evaluate(`() => {
		window.__annLog = [];
		window.__toastLog = [];
		const live = document.getElementById('v2-live');
		if (live) {
			new MutationObserver(() => window.__annLog.push(live.textContent || '')).observe(
				live, {childList: true, characterData: true, subtree: true});
		}
		const box = document.getElementById('v2-toasts');
		if (box) {
			new MutationObserver(() => { window.__toastLog.push(box.textContent || ''); }).observe(
				box, {childList: true, characterData: true, subtree: true});
		}
	}`, nil); err != nil {
		t.Fatalf("安装观察器: %v", err)
	}
}

func TestV2_SimpleUploadCancelAbortsAndRemovesRow(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page := setupV2UploadTestPage(t, baseURL, "#/files")
	installStateObservers(t, page)

	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseUpload := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseUpload)
	var uploadCalls atomic.Int64
	if err := page.Route("**/upload*", func(route playwright.Route) {
		u := strings.Split(route.Request().URL(), "?")[0]
		if !strings.HasSuffix(u, "/upload") {
			_ = route.Continue()
			return
		}
		uploadCalls.Add(1)
		<-release
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusOK),
			Body:    playwright.String(`{"success":true,"outcome":"created"}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route upload: %v", err)
	}

	var filesCalls atomic.Int64
	page.OnRequest(func(r playwright.Request) {
		if strings.HasSuffix(strings.Split(r.URL(), "?")[0], "/api/files") {
			filesCalls.Add(1)
		}
	})
	initialFiles := filesCalls.Load()

	if err := page.Locator("#v2-upload-input").SetInputFiles([]playwright.InputFile{{
		Name: "cancel-me.txt", MimeType: "text/plain", Buffer: []byte("cancel me"),
	}}); err != nil {
		t.Fatalf("选择上传文件: %v", err)
	}
	if err := waitLoc(page, "#v2-uploads .up-row[data-file='cancel-me.txt'][data-state='running']",
		playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("上传行未进入 running: %v", err)
	}
	testutil.WaitFor(t, e2eWindow(0), func() bool { return uploadCalls.Load() == 1 }, "应已发出 1 次上传请求")

	// 点「取消」：行必须立即移除 + 播报已取消（旧实现是死按钮，点了没反应）。
	if _, err := page.Evaluate(`() => {
		const row = document.querySelector('#v2-uploads .up-row[data-file="cancel-me.txt"]');
		const btn = row && Array.from(row.querySelectorAll('button')).find(b => (b.textContent || '').trim() === '取消');
		if (!btn) { return false; }
		btn.click();
		return true;
	}`, nil); err != nil {
		t.Fatalf("点击取消: %v", err)
	}
	if err := waitEval(page, `() => !document.querySelector('#v2-uploads .up-row[data-file="cancel-me.txt"]')`); err != nil {
		t.Fatalf("点击取消后上传行未移除: %v", err)
	}
	// 取消会让 runPool 收尾并刷新列表（等真实刷新请求 = 队列已收尾，无固定等待）。
	testutil.WaitFor(t, e2eWindow(0), func() bool { return filesCalls.Load() > initialFiles },
		"取消后队列应完成并刷新列表")
	releaseUpload()
	live, _ := page.Locator("#v2-live").TextContent()
	if !strings.Contains(live, "已取消上传") || !strings.Contains(live, "cancel-me.txt") {
		t.Fatalf("取消必须播报「已取消上传 <文件名>」，实际 %q", live)
	}
	ann, _ := page.Evaluate(`() => (window.__annLog || []).join('|')`, nil)
	toastLog, _ := page.Evaluate(`() => (window.__toastLog || []).join('|')`, nil)
	s := fmt.Sprint(ann)
	if strings.Contains(s, "已暂停") {
		t.Fatalf("取消后不得误播报「已暂停」: %s", s)
	}
	for _, s := range []string{s, fmt.Sprint(toastLog)} {
		if strings.Contains(s, "已上传") {
			t.Fatalf("取消后不得出现上传成功文案: %s", s)
		}
	}
}

func TestV2_QueuedUploadCancelSkippedAndTargetDirCaptured(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page := setupV2UploadTestPage(t, baseURL, "#/files/sub")
	if err := waitEval(page, `() => window.v2filesView && window.v2filesView.subdir() === 'sub'`); err != nil {
		t.Fatalf("未进入子目录 sub: %v", err)
	}

	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseUpload := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseUpload)
	var mu sync.Mutex
	var paths []string
	if err := page.Route("**/upload*", func(route playwright.Route) {
		u := strings.Split(route.Request().URL(), "?")[0]
		if !strings.HasSuffix(u, "/upload") {
			_ = route.Continue()
			return
		}
		p := route.Request().Headers()["x-file-path"]
		if p == "" {
			p = route.Request().Headers()["X-File-Path"]
		}
		mu.Lock()
		paths = append(paths, p)
		mu.Unlock()
		<-release
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusOK),
			Body:    playwright.String(`{"success":true,"outcome":"created"}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route upload: %v", err)
	}

	// 5 个文件：并发上限 3 ⇒ f1..f3 运行中、f4/f5 排队。取消 f4，然后切到根目录，再放行：
	//  - f4 不得发出任何请求（排队取消生效）；
	//  - f5 必须落到上传开始时的目录 sub/（不是切换后的根目录）。
	files := make([]playwright.InputFile, 0, 5)
	for _, n := range []string{"f1.txt", "f2.txt", "f3.txt", "f4.txt", "f5.txt"} {
		files = append(files, playwright.InputFile{Name: n, MimeType: "text/plain", Buffer: []byte(n)})
	}
	if err := page.Locator("#v2-upload-input").SetInputFiles(files); err != nil {
		t.Fatalf("选择上传文件: %v", err)
	}
	if err := waitLoc(page, "#v2-uploads .up-row[data-file='f4.txt'][data-state='queued']",
		playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("f4 未处于排队态: %v", err)
	}
	testutil.WaitFor(t, e2eWindow(0), func() bool { mu.Lock(); defer mu.Unlock(); return len(paths) >= 3 },
		"前 3 个文件应已并发发出请求")

	if _, err := page.Evaluate(`() => {
		const row = document.querySelector('#v2-uploads .up-row[data-file="f4.txt"]');
		const btn = row && Array.from(row.querySelectorAll('button')).find(b => (b.textContent || '').trim() === '取消');
		if (!btn) { return false; }
		btn.click();
		return true;
	}`, nil); err != nil {
		t.Fatalf("取消排队中的 f4: %v", err)
	}
	if err := waitEval(page, `() => !document.querySelector('#v2-uploads .up-row[data-file="f4.txt"]')`); err != nil {
		t.Fatalf("取消后排队行未移除: %v", err)
	}

	// 运行中切到根目录：排队中的小文件仍须写入上传开始时捕获的 sub/。
	if _, err := page.Evaluate(`() => { location.hash = '#/files'; }`, nil); err != nil {
		t.Fatalf("切回根目录: %v", err)
	}
	if err := waitEval(page, `() => window.v2filesView && window.v2filesView.subdir() === ''`); err != nil {
		t.Fatalf("未切回根目录: %v", err)
	}
	releaseUpload()
	testutil.WaitFor(t, e2eWindow(0), func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(paths) >= 4
	}, "其余文件应完成上传请求（共 4 个）")

	mu.Lock()
	got := append([]string(nil), paths...)
	mu.Unlock()
	sort.Strings(got)
	want := []string{"sub/f1.txt", "sub/f2.txt", "sub/f3.txt", "sub/f5.txt"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("上传目标路径不符（f4 应被跳过、f5 应仍在 sub/）: got %v, want %v", got, want)
	}
}

func TestV2_DownloadShowsStartFeedbackAndGuardsDoubleClick(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page := setupV2UploadTestPage(t, baseURL, "#/files")
	body := `{"files":[{"name":"d.txt","size":3,"is_dir":false,"mod_time":1796850000,"checksum":"c1","volume":"default"}],"total":1}`
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	if _, err := page.Reload(); err != nil {
		t.Fatalf("刷新以加载固定文件列表: %v", err)
	}
	// 拖住 TTL 配置请求（ensureUrlSigTTL）以制造在途窗口，验证连点只触发一次下载。
	releaseCfg := make(chan struct{})
	var releaseOnce sync.Once
	releaseCfgFn := func() { releaseOnce.Do(func() { close(releaseCfg) }) }
	t.Cleanup(releaseCfgFn)
	if err := page.Route("**/api/config", func(route playwright.Route) {
		<-releaseCfg
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route config: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name='d.txt']",
		playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("文件行未渲染: %v", err)
	}
	if _, err := page.Evaluate(`() => {
		window.__anchorClicks = 0;
		HTMLAnchorElement.prototype.click = function () { window.__anchorClicks += 1; };
	}`, nil); err != nil {
		t.Fatalf("替换锚点点击: %v", err)
	}
	btn := page.Locator("#v2-file-body tr[data-name='d.txt'] button[data-action=download]")
	if err := btn.Click(); err != nil {
		t.Fatalf("点下载: %v", err)
	}
	// 在途期间按钮禁用（v2inflight.guard）+ 再点（强制点击）不产生第二次下载。
	if err := waitEval(page, `() => document.querySelector('#v2-file-body tr[data-name="d.txt"] button[data-action=download]').disabled`); err != nil {
		t.Fatalf("下载解析期间按钮应禁用: %v", err)
	}
	if _, err := page.Evaluate(`() => {
		const b = document.querySelector('#v2-file-body tr[data-name="d.txt"] button[data-action=download]');
		b.click();
	}`, nil); err != nil {
		t.Fatalf("连点下载: %v", err)
	}
	releaseCfgFn()
	if err := waitEval(page, `() => {
		const t = document.getElementById('v2-toasts');
		return window.__anchorClicks === 1 && t && (t.textContent || '').indexOf('已开始下载') >= 0;
	}`); err != nil {
		v, _ := page.Evaluate(`() => ({ clicks: window.__anchorClicks,
			toasts: (document.getElementById('v2-toasts') || {}).textContent })`, nil)
		t.Fatalf("下载应有开始反馈且连点只触发一次（%v）: %v", v, err)
	}
}
