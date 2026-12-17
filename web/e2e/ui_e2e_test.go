// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package e2e 提供基于 Playwright 的 Web UI 端到端测试。
// 独立 go.mod 避免污染主仓库依赖。
//
// 本文件承载**进程级共享基础设施**：测试服务装配（testServer）、进程级共享
// Playwright driver + Chromium（sharedBrowser）、每用例隔离 page fixture
// （pageFixture）。具体用例见各 v2_*_e2e_test.go（旧 /ui/ 用例已随旧页移除）。
package e2e

import (
	"fmt"
	"os"
	"sync"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server"
	"github.com/mxschmitt/playwright-go"
)

// testServer 启动 sproxy 测试实例并返回 baseURL 和 cleanup。
// opts 为可选参数，第一个 bool 表示是否启用版本管理。薄委托 testServerCfg，
// 签名与语义（含无凭据前提）保持不变。
func testServer(t *testing.T, opts ...bool) (string, *server.Config, func()) {
	t.Helper()
	return testServerCfg(t, func(cfg *server.Config) {
		if len(opts) > 0 && opts[0] {
			cfg.Versioning.Enabled = true
			cfg.Versioning.MaxVersions = 10
		}
	})
}

// sharedBrowser 是**整个测试进程共享**的 Playwright driver + Chromium 实例。
//
// 为什么要共享（2026-12-01 UI E2E 耗时分析）：`pageFixture` 被大量用例调用，每个都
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
