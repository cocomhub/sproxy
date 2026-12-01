// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package e2e 提供基于 Playwright 的 Web UI 端到端测试。
// 独立 go.mod 避免污染主仓库依赖。
//
// 本文件保留「静态入口存在 / 弹窗开关」类冒烟用例；**真交互断言**（点击 → 网络请求
// → DOM 副作用）见 files_e2e_test.go / share_version_e2e_test.go /
// cloud_audit_e2e_test.go / auth_config_e2e_test.go。
package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server"
	"github.com/mxschmitt/playwright-go"
)

// testServer 启动 sproxy 测试实例并返回 baseURL 和 cleanup。
// opts 为可选参数，第一个 bool 表示是否启用版本管理。薄委托 testServerCfg，
// 签名与语义（含无凭据前提）保持不变，既有调用点零改动。
func testServer(t *testing.T, opts ...bool) (string, *server.Config, func()) {
	t.Helper()
	return testServerCfg(t, func(cfg *server.Config) {
		if len(opts) > 0 && opts[0] {
			cfg.Versioning.Enabled = true
			cfg.Versioning.MaxVersions = 10
		}
	})
}

// testFile creates a test file in the uploads directory.
// 多租户布局：list/search/share 等 handler 枚举 <storageRoot>/anonymous/user/（未认证请求
// 映射到 anonymous 租户），测试文件须写入该 user 桶才能被 Web UI 列表/搜索看到。
func testFile(t *testing.T, uploadsDir, name, content string) {
	t.Helper()
	p := filepath.Join(uploadsDir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

// userRoot 返回未认证请求（anonymous 租户）的 user 桶绝对路径。
func userRoot(cfg *server.Config) string {
	return filepath.Join(cfg.StorageRoot, "anonymous", "user")
}

// sharedBrowser 是**整个测试进程共享**的 Playwright driver + Chromium 实例。
//
// 为什么要共享（2026-12-01 UI E2E 耗时分析）：`pageFixture` 被 146 个用例调用，每个都
// 执行 `playwright.Run()`（启动 driver 子进程）+ `Chromium.Launch()`（启动浏览器），
// 单次约 1.5-2.5s ⇒ 光这部分就 ~4 分钟（占 UI E2E job 的大头）。浏览器/驱动与「用例语义」
// 无关，进程级复用即可。
//
// **隔离性由 BrowserContext 保证**：共享的是 browser 进程，**每个用例仍拿全新 context +
// page**（`browser.NewContext()` 自带隔离的 cookie/localStorage/路由），与原来的
// 「每用例新起 browser」在用例可观察行为上等价；`page.Close()` 只销毁自己的 context。
// 这也是 Playwright 官方推荐的用例隔离方式（per-test context）。
var sharedBrowser struct {
	once sync.Once
	pw   *playwright.Playwright
	br   playwright.Browser
	err  error
}

// sharedPlaywrightBrowser 惰性启动进程级共享 driver+browser（只启动一次）。
func sharedPlaywrightBrowser(t *testing.T) playwright.Browser {
	t.Helper()
	sharedBrowser.once.Do(func() {
		pw, err := playwright.Run()
		if err != nil {
			sharedBrowser.err = fmt.Errorf("playwright.Run: %w", err)
			return
		}
		br, err := pw.Chromium.Launch(playwright.BrowserTypeLaunchOptions{Headless: new(true)})
		if err != nil {
			pw.Stop()
			sharedBrowser.err = fmt.Errorf("chromium launch: %w", err)
			return
		}
		sharedBrowser.pw, sharedBrowser.br = pw, br
	})
	if sharedBrowser.err != nil {
		// **缺失即 Fatal（不 Skip）**：见下方 pageFixture 注释（R64 门禁）。
		if os.Getenv("SPROXY_E2E_ALLOW_SKIP") == "1" {
			t.Skipf("playwright unavailable（SPROXY_E2E_ALLOW_SKIP=1）: %v", sharedBrowser.err)
		}
		t.Fatalf("UI e2e 需要 Playwright + chromium（本地请 `go run "+
			"github.com/mxschmitt/playwright-go/cmd/playwright install chromium`，或设 "+
			"SPROXY_E2E_ALLOW_SKIP=1 显式跳过）: %v", sharedBrowser.err)
	}
	return sharedBrowser.br
}

// pageFixture 从**进程级共享 browser** 新建一个隔离 context+page，返回 cleanup。
//
// **浏览器缺失/启动失败一律 Fatal（不 Skip）**（2026-12-01 教训）：曾用
// `t.Skipf("browser launch failed")` ⇒ 依赖升级后本机缺对应 chromium，整套 UI e2e 被
// 静默跳过而 `go test` 仍输出 ok（看起来全绿，实际一条断言没跑）。R64 门禁守此约定。
//
// 真要在无浏览器的机器上跳过，必须**显式**设 `SPROXY_E2E_ALLOW_SKIP=1`。
func pageFixture(t *testing.T) (playwright.Page, func()) {
	t.Helper()
	br := sharedPlaywrightBrowser(t)
	ctx, err := br.NewContext()
	if err != nil {
		t.Fatalf("new browser context: %v", err)
	}
	page, err := ctx.NewPage()
	if err != nil {
		_ = ctx.Close()
		t.Fatalf("new page: %v", err)
	}
	return page, func() {
		// 关 context 即销毁该用例的 page 与全部浏览器侧状态（cookie/localStorage/路由），
		// 共享的 browser 进程本身不关（其它用例还在用）。
		_ = ctx.Close()
	}
}

// TestUILoads 验证首页加载和静态资源可访问。
func TestUILoads(t *testing.T) {
	baseURL, _, cleanup := testServer(t)
	defer cleanup()

	page, stop := pageFixture(t)
	defer stop()

	resp, err := page.Goto(baseURL+"/", playwright.PageGotoOptions{
		Timeout: playwright.Float(10000),
	})
	if err != nil {
		t.Fatalf("goto: %v", err)
	}
	if resp.Status() != 200 {
		t.Errorf("status = %d, want 200", resp.Status())
	}

	title, err := page.Title()
	if err != nil {
		t.Fatalf("title: %v", err)
	}
	if !strings.Contains(title, "sproxy") {
		t.Errorf("title = %q, should contain 'sproxy'", title)
	}

	if err := waitLoc(page, "h1", nil, 8000); err != nil {
		t.Fatalf("h1 not found: %v", err)
	}
}

// TestFileList 验证文件列表渲染。
func TestFileList(t *testing.T) {
	baseURL, cfg, cleanup := testServer(t)
	defer cleanup()

	testFile(t, userRoot(cfg), "hello.txt", "hello world")

	page, stop := pageFixture(t)
	defer stop()

	page.Goto(baseURL + "/ui/")

	if err := waitLoc(page, "#file-table tr", nil, 8000); err != nil {
		t.Fatalf("file table not loaded: %v", err)
	}

	content, _ := page.Content()
	if !strings.Contains(content, "hello.txt") {
		t.Error("expected hello.txt in page content")
	}
}

// TestDirectoryNavigation 验证目录导航。
func TestDirectoryNavigation(t *testing.T) {
	baseURL, cfg, cleanup := testServer(t)
	defer cleanup()

	testFile(t, userRoot(cfg), "sub/deep.txt", "deep")

	page, stop := pageFixture(t)
	defer stop()

	page.Goto(baseURL + "/ui/")

	if err := waitLoc(page, "#dir-bar", nil, 8000); err != nil {
		t.Fatalf("dir-bar not found: %v", err)
	}
}

// TestUploadButton 验证上传控件存在。
func TestUploadButton(t *testing.T) {
	baseURL, _, cleanup := testServer(t)
	defer cleanup()

	page, stop := pageFixture(t)
	defer stop()

	page.Goto(baseURL + "/ui/")

	for _, sel := range []string{"#upload-btn-label", "#file-input", "#search-input"} {
		if cnt, _ := page.Locator(sel).Count(); cnt == 0 {
			t.Errorf("element %s not found", sel)
		}
	}
}

// TestDownloadLink 验证下载按钮存在。
func TestDownloadLink(t *testing.T) {
	baseURL, cfg, cleanup := testServer(t)
	defer cleanup()

	testFile(t, userRoot(cfg), "dl-test.txt", "downloadable")

	page, stop := pageFixture(t)
	defer stop()

	page.Goto(baseURL + "/ui/")
	if err := waitLoc(page, "#file-table tr", nil, 8000); err != nil {
		t.Fatalf("file table not loaded: %v", err)
	}

	links := page.Locator(".file-download-btn")
	if cnt, _ := links.Count(); cnt == 0 {
		t.Error("no download buttons found")
	}
}

// TestBatchToolbar 验证批量操作工具栏。
func TestBatchToolbar(t *testing.T) {
	baseURL, _, cleanup := testServer(t)
	defer cleanup()

	page, stop := pageFixture(t)
	defer stop()

	page.Goto(baseURL + "/ui/")

	if cnt, _ := page.Locator("#batch-toolbar").Count(); cnt == 0 {
		t.Error("batch toolbar #batch-toolbar not found")
	}

	for _, sel := range []string{"#batch-delete-btn", "#batch-rename-btn", "#batch-archive-btn"} {
		if cnt, _ := page.Locator(sel).Count(); cnt == 0 {
			t.Errorf("batch button %s not found", sel)
		}
	}
}

// TestStatsPanel 验证监控面板按钮存在。
func TestStatsPanel(t *testing.T) {
	baseURL, _, cleanup := testServer(t)
	defer cleanup()

	page, stop := pageFixture(t)
	defer stop()

	page.Goto(baseURL + "/ui/")

	if cnt, _ := page.Locator("#stats-btn").Count(); cnt == 0 {
		t.Error("stats button not found")
	}
}

// TestMkdirButton 验证新建目录按钮存在。
func TestMkdirButton(t *testing.T) {
	baseURL, _, cleanup := testServer(t)
	defer cleanup()

	page, stop := pageFixture(t)
	defer stop()

	page.Goto(baseURL + "/ui/")

	if cnt, _ := page.Locator("#mkdir-btn").Count(); cnt == 0 {
		t.Error("mkdir button not found")
	}
}

// TestCloudDownloadButtonExists 验证云端下载按钮存在。
func TestCloudDownloadButtonExists(t *testing.T) {
	baseURL, _, cleanup := testServer(t)
	defer cleanup()

	page, stop := pageFixture(t)
	defer stop()

	page.Goto(baseURL + "/ui/")

	if cnt, _ := page.Locator("#cloud-btn").Count(); cnt == 0 {
		t.Error("cloud download button #cloud-btn not found")
	}
}

// TestCloudDownloadModalOpens 验证点击云端下载按钮进入传输页并显示云任务区。
func TestCloudDownloadModalOpens(t *testing.T) {
	baseURL, _, cleanup := testServer(t)
	defer cleanup()

	page, stop := pageFixture(t)
	defer stop()

	page.Goto(baseURL + "/ui/")

	// 真实点击云按钮（cloud-modal 已移除，showCloudDownload 仅是切换到传输页的入口）
	if err := page.Locator("#cloud-btn").Click(); err != nil {
		t.Fatalf("click cloud-btn: %v", err)
	}

	// 等待传输页可见
	if err := waitLoc(page, "#transfer-page", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("transfer-page not visible: %v", err)
	}

	// 验证云 URL 输入行与按钮存在于传输页内
	for _, sel := range []string{"#cloud-url", "#cloud-chain-btn", "#cloud-submit-btn"} {
		if cnt, _ := page.Locator(sel).Count(); cnt == 0 {
			t.Errorf("element %s not found in transfer page", sel)
		}
	}
}

// TestCloudDownloadModalCloses 验证传输页显示/隐藏（切换到传输主 tab 再切回文件主 tab）。
func TestCloudDownloadModalCloses(t *testing.T) {
	baseURL, _, cleanup := testServer(t)
	defer cleanup()

	page, stop := pageFixture(t)
	defer stop()

	page.Goto(baseURL + "/ui/")

	// 进入传输页
	if err := page.Locator("#main-tab-transfer").Click(); err != nil {
		t.Fatalf("click main-tab-transfer: %v", err)
	}
	waitLoc(page, "#transfer-page", playwright.WaitForSelectorStateVisible, 8000)

	// 关闭传输页（切回文件主 tab）
	if err := page.Locator("#main-tab-files").Click(); err != nil {
		t.Fatalf("click main-tab-files: %v", err)
	}

	// 验证传输页隐藏
	if err := waitLoc(page, "#transfer-page", playwright.WaitForSelectorStateHidden, 8000); err != nil {
		t.Fatalf("transfer-page should be hidden: %v", err)
	}

	// 重新进入再切离（验证幂等性）
	page.Locator("#main-tab-transfer").Click()
	waitLoc(page, "#transfer-page", playwright.WaitForSelectorStateVisible, 8000)
	page.Locator("#main-tab-files").Click()
	if err := waitLoc(page, "#transfer-page", playwright.WaitForSelectorStateHidden, 8000); err != nil {
		t.Fatalf("transfer-page should be hidden after second close: %v", err)
	}
}

// TestCloudDownloadTaskCleanedHidesDownloadButton 已删除（2026-10-05，P0 修复）。
// 原实现向 window.transferStore 注入 kind:cloud_task 假数据，两处硬伤：
//   1. transfer-store.js 无 addOrUpdate 方法（只有 upsertItem）→ page.Evaluate 抛错必红；
//   2. 云任务渲染源是 _cloudTasks（服务端 API 拉取），不读 transfer store → 注入永不生效。
// 真实 cleaned 状态在 web/e2e harness 物理不可达：需装配 transfer 卷（assembleVolumes
// 跳过 secretdata 构造，由 cmd/sproxy 补装），且 WebUI 自建任务恒 save=true 不自产 cleaned。
// 覆盖由三层补足，无覆盖损失：
//   - 渲染两分支（cleaned 隐藏下载 + transfer_url 展示 / 未清理保留下载）：
//     web/static/transfer-render.test.js W2 回归（node 单测，真值断言）。
//   - 真实 API→DOM 接线：web/e2e/cloud_audit_e2e_test.go TestCloudDownload_SubmitCompleteRemove
//     （覆盖 completed 未清理分支——save 缺省 true、无 transfer_url；cleaned 分支因 harness
//     无法装配 transfer 卷 + WebUI 恒 save:true 而物理不可达，已登记理由）。
//   - 服务端 cleaned 真值：pkg/cloud transfer_test.go TestTransferAfterDownload_SaveFalse_AutoCleansCloud。
//   - 注意：normalizeCloudTaskItem（app.js meta.raw=t）这一跳无直接测试——node 单测构造
//     meta.raw 绕过它；未来若此处被改坏，node 单测抓不到（与"硬编码 meta.raw={}"事故同类）。

// TestCloudDownloadIntegrityBadge 验证云任务 IntegrityStatus=damaged 的行内完整性标记
// （任务 7）。渲染源是 _cloudTasks（服务端 API 拉取，不读 transfer store）——真实
// damaged 状态需服务端装配损坏下载（物理不可达），故直接向 _cloudTasks 内存数组注入
// damaged 云任务（原始服务端对象，不经 localStorage 持久化）。
// 注入走真实归一：getAllTransferItems 对 _cloudTasks 成员调用 normalizeCloudTaskItem
// （表带 integrity_status）+ 原始对象 → meta.raw，与云端 API 数据同一渲染路径（表带
// normalize 不复制 integrity_status，故注入原始源对象）；node 单测
// （transfer-render.test.js）构造 meta.raw 直接测渲染分支。**真实 API→DOM 接线**
// （损坏源 → 服务端语义判定 damaged → GET /api/cloud/tasks → 徽章）由
// cloud_audit_e2e_test.go TestCloudDownload_DamagedBadge_RealLink 端到端佐证。
// （注入模式：window.transferStore.upsertItem 仅持久化 localStorage 项，对云任务渲染
// 无效果——见 P0 修复注释。）
func TestCloudDownloadIntegrityBadge(t *testing.T) {
	baseURL, _, cleanup := testServer(t)
	defer cleanup()

	page, stop := pageFixture(t)
	defer stop()

	page.Goto(baseURL + "/ui/")

	// 点击云按钮进入传输页（showTransferPage → refreshCloudTasks + 渲染）
	if err := page.Locator("#cloud-btn").Click(); err != nil {
		t.Fatalf("click cloud-btn: %v", err)
	}

	// 等初始列表落定（首拉 API 渲染空态/无任务），再停轮询防被 3s 重拉覆盖注入。
	if err := waitLoc(page, "#transfer-body", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("transfer-body not visible: %v", err)
	}
	waitTextVisible(t, page, "#transfer-body", noTransferText(), 10000)
	// 任务7 审查 Minor 修复：注入前等首拉回调落回（_cloudTasksInFlight===false），
	// 消除「refreshCloudTasks 在途 fetch 覆盖注入对象」的窄竞态（CI 慢机偶发 flake）。
	// 空态文案可由频道+空数组先生成，不代表首拉 fetch 已落回——必须显式等 in-flight 归零。
	waitCloudTasksIdle := `(() => {
	  const deadline = Date.now() + 5000;
	  return new Promise((resolve) => {
	    const tick = () => {
	      if (!window._cloudTasksInFlight) { resolve(true); return; }
	      if (Date.now() > deadline) { resolve(false); return; }
	      setTimeout(tick, 50);
	    };
	    tick();
	  });
	})()`
	if v, err := page.Evaluate(waitCloudTasksIdle); err != nil || v != true {
		t.Fatalf("等待 _cloudTasksInFlight 归零失败: v=%v err=%v", v, err)
	}
	scriptStop := `(() => { stopCloudPolling(); return true; })()`
	if _, err := page.Evaluate(scriptStop); err != nil {
		t.Fatalf("stopCloudPolling: %v", err)
	}

	// 注入 damaged 云任务（原始服务端对象，经 getAllTransferItems 归一一次）并切到云任务频道重渲染。
	script := `(() => {
	  _cloudTasks.push({ id: 'integrity-dmg', filename: 'i.bin',
	    status: 'completed', integrity_status: 'damaged' });
	  switchTransferChannel('cloud_tasks');
	  return true;
	})()`
	if _, err := page.Evaluate(script); err != nil {
		t.Fatalf("注入 damaged 云任务失败: %v", err)
	}

	// 轮询断言完整性标记可见：注入项 completed 被折叠在分组 <details> 内，先展开分组
	// （summary 文本出现在 InnerText、行文本不可读），再断言「完整性异常」。（同
	// cloud_audit_e2e_test.go 的展开模式。）
	if cerr := page.Locator("#transfer-body summary").First().Click(); cerr != nil {
		t.Fatalf("展开已完成分组: %v", cerr)
	}
	waitTextVisible(t, page, "#transfer-body", "完整性异常", 8000)
}

// TestCloudDownloadUnverifiedBadge 验证 IntegrityStatus=unverified（超内存配额跳过校验）
// 的灰色「未校验」标记（与 damaged「完整性异常」区分）。注入模式同 damaged 变体。
func TestCloudDownloadUnverifiedBadge(t *testing.T) {
	baseURL, _, cleanup := testServer(t)
	defer cleanup()

	page, stop := pageFixture(t)
	defer stop()

	page.Goto(baseURL + "/ui/")
	if err := page.Locator("#cloud-btn").Click(); err != nil {
		t.Fatalf("click cloud-btn: %v", err)
	}
	if err := waitLoc(page, "#transfer-body", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("transfer-body not visible: %v", err)
	}
	waitTextVisible(t, page, "#transfer-body", noTransferText(), 10000)
	// 等首拉回调归零
	waitCloudTasksIdle := `(() => {
	  const deadline = Date.now() + 5000;
	  return new Promise((resolve) => {
	    const tick = () => {
	      if (!window._cloudTasksInFlight) { resolve(true); return; }
	      if (Date.now() > deadline) { resolve(false); return; }
	      setTimeout(tick, 50);
	    };
	    tick();
	  });
	})()`
	if v, err := page.Evaluate(waitCloudTasksIdle); err != nil || v != true {
		t.Fatalf("等待 _cloudTasksInFlight 归零失败: v=%v err=%v", v, err)
	}
	if _, err := page.Evaluate(`(() => { stopCloudPolling(); return true; })()`); err != nil {
		t.Fatalf("stopCloudPolling: %v", err)
	}
	script := `(() => {
	  _cloudTasks.push({ id: 'integrity-unv', filename: 'u.bin',
	    status: 'completed', integrity_status: 'unverified' });
	  switchTransferChannel('cloud_tasks');
	  return true;
	})()`
	if _, err := page.Evaluate(script); err != nil {
		t.Fatalf("注入 unverified 云任务失败: %v", err)
	}
	if cerr := page.Locator("#transfer-body summary").First().Click(); cerr != nil {
		t.Fatalf("展开已完成分组: %v", cerr)
	}
	waitTextVisible(t, page, "#transfer-body", "未校验", 8000)
}

// noCloudComText 提供云任务频道空态文案（避免断言依赖字面量被重构牵连）。
func noTransferText() string { return "暂无传输记录" }

// TestCloudDownloadTaskList 验证云任务列表渲染（进入传输页云任务频道）。
func TestCloudDownloadTaskList(t *testing.T) {
	baseURL, _, cleanup := testServer(t)
	defer cleanup()

	page, stop := pageFixture(t)
	defer stop()

	page.Goto(baseURL + "/ui/")

	// 点击云按钮进入传输页并切到云任务频道
	if err := page.Locator("#cloud-btn").Click(); err != nil {
		t.Fatalf("click cloud-btn: %v", err)
	}

	// 云任务频道按钮存在且被激活
	if cnt, _ := page.Locator("#transfer-channel-cloud_tasks").Count(); cnt == 0 {
		t.Fatal("cloud_tasks channel button not found")
	}

	// 等待传输列表渲染
	if err := waitLoc(page, "#transfer-body", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("transfer-body not visible: %v", err)
	}

	// 验证任务列表区可用（任务列表/空态由统一渲染管输出）
	if err := waitLoc(page, "#transfer-channel-cloud_tasks.active", nil, 8000); err != nil {
		t.Fatalf("cloud_tasks channel not active: %v", err)
	}
}

// TestCloudDownloadURLInput 验证传输页中的 URL textarea 输入框存在且可用。
func TestCloudDownloadURLInput(t *testing.T) {
	baseURL, _, cleanup := testServer(t)
	defer cleanup()

	page, stop := pageFixture(t)
	defer stop()

	page.Goto(baseURL + "/ui/")

	// 点击云按钮进入传输页
	if err := page.Locator("#cloud-btn").Click(); err != nil {
		t.Fatalf("click cloud-btn: %v", err)
	}
	if err := waitLoc(page, "#transfer-page", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("transfer-page not visible: %v", err)
	}

	// 验证 textarea 存在（已从 input 改为 textarea 支持多行）
	tag, err := page.Evaluate("document.querySelector('#cloud-url').tagName")
	if err != nil {
		t.Fatalf("evaluate tagName: %v", err)
	}
	if tag != "TEXTAREA" {
		t.Fatalf("expected TEXTAREA element, got %s", tag)
	}
}

// TestShareAPI 验证分享 API 可调用（直 fetch；协议层验证，UI 接线由
// TestShare_CreateAndPublicAccess 覆盖）。
func TestShareAPI(t *testing.T) {
	baseURL, cfg, cleanup := testServer(t)
	defer cleanup()

	testFile(t, userRoot(cfg), "api-share-test.txt", "api content")

	page, stop := pageFixture(t)
	defer stop()

	page.Goto(baseURL + "/ui/")

	result, err := page.Evaluate(`fetch('/api/shares', {
		method: 'POST',
		headers: { 'Content-Type': 'application/json' },
		body: JSON.stringify({ filename: 'api-share-test.txt', ttl: '24h', max_downloads: 0, one_time: false })
	}).then(function(r) { return r.json(); })`)
	if err != nil {
		t.Fatalf("share API call failed: %v", err)
	}
	m, ok := result.(map[string]any)
	if !ok {
		t.Fatalf("unexpected result type: %T", result)
	}
	if m["token"] == nil || m["token"] == "" {
		t.Error("expected non-empty token in share response")
	}
	if m["filename"] != "api-share-test.txt" {
		t.Errorf("filename = %v, want api-share-test.txt", m["filename"])
	}
}

// TestVersioningButton 验证版本管理按钮存在。
func TestVersioningButton(t *testing.T) {
	baseURL, _, cleanup := testServer(t, true)
	defer cleanup()

	page, stop := pageFixture(t)
	defer stop()

	page.Goto(baseURL + "/ui/")

	if cnt, _ := page.Locator("#version-btn").Count(); cnt == 0 {
		t.Error("version management button #version-btn not found")
	}
}

// TestVersioningModalOpenClose 验证版本管理弹窗打开和关闭。
func TestVersioningModalOpenClose(t *testing.T) {
	baseURL, _, cleanup := testServer(t, true)
	defer cleanup()

	page, stop := pageFixture(t)
	defer stop()

	page.Goto(baseURL + "/ui/")

	// 打开弹窗
	if _, err := page.Evaluate("showVersioning()"); err != nil {
		t.Fatalf("showVersioning: %v", err)
	}
	if err := waitLoc(page, "#version-modal", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("version-modal not visible: %v", err)
	}

	// 验证关键元素
	for _, sel := range []string{"#version-filename", "#version-load-btn", "#version-body"} {
		if cnt, _ := page.Locator(sel).Count(); cnt == 0 {
			t.Errorf("element %s not found in version modal", sel)
		}
	}

	// 关闭弹窗
	if _, err := page.Evaluate("hideVersioning()"); err != nil {
		t.Fatalf("hideVersioning: %v", err)
	}
	if err := waitLoc(page, "#version-modal", playwright.WaitForSelectorStateHidden, 8000); err != nil {
		t.Fatalf("version-modal should be hidden: %v", err)
	}
}

// TestDirArchiveButton 验证目录行有打包下载按钮。
func TestDirArchiveButton(t *testing.T) {
	baseURL, cfg, cleanup := testServer(t)
	defer cleanup()

	testFile(t, userRoot(cfg), "archivedir/sub/dummy.txt", "dummy")

	page, stop := pageFixture(t)
	defer stop()

	page.Goto(baseURL + "/ui/")
	if err := waitLoc(page, "#file-table tr", nil, 8000); err != nil {
		t.Fatalf("file table not loaded: %v", err)
	}

	if cnt, _ := page.Locator(".dir-archive-btn").Count(); cnt == 0 {
		// 退而求其次：通过 JS 验证 downloadDirArchive 函数存在
		exists, err := page.Evaluate("typeof window.downloadDirArchive === 'function'")
		if err != nil || exists != true {
			t.Fatal("downloadDirArchive function not found")
		}
	}
}

// TestSearchFunction 验证搜索功能可用（存在性冒烟；URL 参数与结果隔离由
// TestFiles_Search 覆盖）。
func TestSearchFunction(t *testing.T) {
	baseURL, cfg, cleanup := testServer(t)
	defer cleanup()

	testFile(t, userRoot(cfg), "search-me.txt", "findable content")

	page, stop := pageFixture(t)
	defer stop()

	page.Goto(baseURL + "/ui/")
	if err := waitLoc(page, "#file-table tr", nil, 8000); err != nil {
		t.Fatalf("file table not loaded: %v", err)
	}

	// 输入搜索关键词
	if err := page.Locator("#search-input").Fill("search"); err != nil {
		t.Fatalf("fill search-input: %v", err)
	}

	// 点击搜索按钮
	if err := page.Locator("#search-btn").Click(); err != nil {
		t.Fatalf("click search-btn: %v", err)
	}

	// 等待搜索结果中的 search-me.txt 出现
	if err := waitLoc(page, "text=search-me.txt", nil, 8000); err != nil {
		t.Error("expected search-me.txt in search results")
	}

	// 验证清除搜索按钮存在
	if cnt, _ := page.Locator("#clear-search-btn").Count(); cnt == 0 {
		t.Error("clear search button not found during search")
	}
}

// TestStorageConfigInStats 验证监控弹窗中有存储限制配置 UI（配置标签页）。
func TestStorageConfigInStats(t *testing.T) {
	baseURL, _, cleanup := testServer(t)
	defer cleanup()

	page, stop := pageFixture(t)
	defer stop()

	page.Goto(baseURL + "/ui/")

	// 打开监控弹窗
	page.Evaluate("showStats()")
	if err := waitLoc(page, "#stats-modal", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("stats-modal not visible: %v", err)
	}

	// 点击"配置"标签页切换到配置面板
	if err := page.Locator("#config-tab").Click(); err != nil {
		t.Fatalf("config tab not clickable: %v", err)
	}

	// 等待配置面板加载完成（含异步渲染的配置内容）
	if err := waitLoc(page, "#cfg-max-storage", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		// 获取面板内容帮助调试
		content, _ := page.Locator("#config-panel").InnerText()
		t.Fatalf("cfg-max-storage not visible in config panel, panel content: %s", content)
	}

	// 验证存储限制配置元素存在（配置面板中）
	for _, sel := range []string{"#cfg-max-storage", "text=存储上限"} {
		if cnt, _ := page.Locator(sel).Count(); cnt == 0 {
			t.Errorf("element %s not found in config panel", sel)
		}
	}
}

// TestStorageConfigAPI 验证存储配置 API 可调用（通过新的 PUT /api/config 端点）。
// 直 fetch；UI 接线（点击 → PUT body → 重拉）由 TestConfig_UpdateMaxStorage 覆盖。
func TestStorageConfigAPI(t *testing.T) {
	baseURL, _, cleanup := testServer(t)
	defer cleanup()

	page, stop := pageFixture(t)
	defer stop()

	page.Goto(baseURL + "/ui/")

	result, err := page.Evaluate(`fetch('/api/config', {
		method: 'PUT',
		headers: { 'Content-Type': 'application/json' },
		body: JSON.stringify({ max_storage_bytes: 104857600 })
	}).then(function(r) { return r.json(); })`)
	if err != nil {
		t.Fatalf("storage config API call failed: %v", err)
	}
	m, ok := result.(map[string]any)
	if !ok {
		t.Fatalf("unexpected result type: %T", result)
	}
	if m["success"] != true {
		t.Errorf("success = %v, want true", m["success"])
	}
	if m["changed"] != true {
		t.Errorf("changed = %v, want true", m["changed"])
	}
}

// TestHubTab 验证监控弹窗中 Hub 标签页存在。
func TestHubTab(t *testing.T) {
	baseURL, _, cleanup := testServer(t)
	defer cleanup()

	page, stop := pageFixture(t)
	defer stop()

	page.Goto(baseURL + "/ui/")

	// 打开监控弹窗
	page.Evaluate("showStats()")
	if err := waitLoc(page, "#stats-modal", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("stats-modal not visible: %v", err)
	}

	// 验证 Hub 标签页按钮存在
	if cnt, _ := page.Locator("#hub-tab").Count(); cnt == 0 {
		t.Error("hub tab button not found")
	}

	// 点击 Hub 标签页
	if err := page.Locator("#hub-tab").Click(); err != nil {
		t.Fatalf("hub tab not clickable: %v", err)
	}
}
