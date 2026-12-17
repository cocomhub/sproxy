// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// cloud_tasks_panel_e2e_test.go — 「云端任务」v2 真交互 E2E。
//
// 覆盖（v2 面）：
//   - TestV2CloudTable_DestructiveActionNeedsConfirm：破坏性任务动作
//     （retry_transfer_overwrite）必须用户显式确认——确认前零请求、取消仍零请求、
//     确认后恰好一次 POST；
//   - TestV2CloudTasks_RetryFromURLUsesDialog：「换链接重试」用 v2 对话框（本地校验）
//     而非原生 prompt——非法链接本地拦截、合法链接恰好一次 POST。
//
// 用**真实失败任务**（不可达源）而非 mock，避免 false-green。

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server"
	"github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/mxschmitt/playwright-go"
)

// waitFailedTask 轮询直到存在 failed 任务（服务端异步）。
func waitFailedTask(t *testing.T, baseURL string) {
	t.Helper()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	deadline := time.After(20 * time.Second)
	for {
		resp, err := testutil.HTTPGet(baseURL + "/api/cloud/tasks")
		if err == nil {
			var payload struct {
				Tasks []struct {
					Status string `json:"status"`
				} `json:"tasks"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&payload)
			resp.Body.Close()
			for _, tk := range payload.Tasks {
				if tk.Status == "failed" {
					return
				}
			}
		}
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatal("20s 内没有任务进入 failed")
		}
	}
}

// TestV2CloudTable_DestructiveActionNeedsConfirm 锁定「破坏性任务动作必须用户显式确认」。
//
// `retry_transfer_overwrite` 是服务端 plan 里唯一的破坏性动作（目标已存在时覆盖写入、
// 无备份、不可撤销）。此前点一下即执行；批量里已排除，**单条**这条路必须确认。
// 判据（不依赖真实 conflict 任务）：直接驱动共享层 `v2cloudTable.perform`
// （传输页与控制台都经它），用桩 api 记录请求 —— 确认前**零请求**，确认后一次请求。
func TestV2CloudTable_DestructiveActionNeedsConfirm(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, func(c *server.Config) {
		c.CloudDownloadAllowPrivate = true
	})
	defer cleanup()

	page, stop := pageFixture(t)
	defer stop()
	if _, err := page.Goto(baseURL + "/ui/v2/"); err != nil {
		t.Fatalf("打开 /ui/v2/: %v", err)
	}
	if err := waitLoc(page, ".nav[data-route=files]", playwright.WaitForSelectorStateVisible, 15000); err != nil {
		t.Fatalf("v2 壳层未就绪: %v", err)
	}

	// 桩 api：记录所有请求路径（不真的打服务端，避免造 conflict 任务的复杂度）。
	if _, err := page.Evaluate(`() => {
		window.__calls = [];
		window.__stubApi = { json: function (m, p) { window.__calls.push(m + ' ' + p); return Promise.resolve({}); } };
		window.v2cloudTable.perform('retry_transfer_overwrite',
			{ id: 'TASK-1', filename: 'demo.bin' }, window.__stubApi, function () {});
	}`, nil); err != nil {
		t.Fatalf("驱动 perform: %v", err)
	}
	// ① 确认框必须出现（且带「覆盖」说明）。
	if err := waitLoc(page, "#v2-confirm [data-act=ok]", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("覆盖转存未弹出确认框: %v", err)
	}
	if msg, _ := page.Evaluate(`() => (document.querySelector('#v2-confirm-msg') || {}).textContent || ''`, nil); !strings.Contains(fmt.Sprint(msg), "覆盖") {
		t.Fatalf("确认框未说明覆盖风险: %q", msg)
	}
	// ② 确认前**零请求**（这是本用例的核心：以前点一下就发）。
	if calls, _ := page.Evaluate(`() => window.__calls.length`, nil); fmt.Sprint(calls) != "0" {
		t.Fatalf("确认前已发出请求（破坏性动作未经确认即执行）: %v", calls)
	}
	// ③ 取消 ⇒ 仍零请求。
	if err := page.Locator("#v2-confirm [data-act=cancel]").Click(); err != nil {
		t.Fatalf("取消确认框: %v", err)
	}
	if calls, _ := page.Evaluate(`() => window.__calls.length`, nil); fmt.Sprint(calls) != "0" {
		t.Fatalf("取消后仍发出请求: %v", calls)
	}
	// ④ 再次操作并确认 ⇒ 恰好一次 POST /actions。
	if _, err := page.Evaluate(`() => {
		window.v2cloudTable.perform('retry_transfer_overwrite',
			{ id: 'TASK-1', filename: 'demo.bin' }, window.__stubApi, function () {});
	}`, nil); err != nil {
		t.Fatalf("再次驱动 perform: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm [data-act=ok]", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("第二次未弹确认框: %v", err)
	}
	if err := page.Locator("#v2-confirm [data-act=ok]").Click(); err != nil {
		t.Fatalf("确认覆盖写入: %v", err)
	}
	if _, err := page.WaitForFunction(`() => window.__calls.length === 1`, nil,
		playwright.PageWaitForFunctionOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("确认后未发出且仅发出一次请求: %v", err)
	}
	if calls, _ := page.Evaluate(`() => window.__calls[0]`, nil); !strings.Contains(fmt.Sprint(calls), "/api/cloud/tasks/TASK-1/actions") {
		t.Fatalf("确认后请求路径不对: %v", calls)
	}
}

// TestV2CloudTasks_RetryFromURLUsesDialog 锁定「换链接重试」用 v2 对话框而非原生 prompt。
//
// 背景：`window.prompt` 阻塞渲染进程、无样式，且**无法做输入校验** —— 用户输入非法链接只能
// 等服务端 400，看不出哪里错。改为 v2confirm.input：本地即时校验 + 失败可改 + 提交带 url。
// 判据（真实失败任务）：点「换链接重试」→ 出现 `#v2-confirm-input`（不是原生存取框）
// → 填非法值提交仍停留并给出原因 → 填合法值提交 ⇒ 恰好一次 POST，body 含该 url。
func TestV2CloudTasks_RetryFromURLUsesDialog(t *testing.T) {
	// sproxy:serial: Playwright 单浏览器上下文 + 真实服务端
	baseURL, _, cleanup := testServerCfg(t, func(c *server.Config) {
		c.CloudDownloadAllowPrivate = true
		c.CloudMaxRetries = 1
		c.CloudRetryDelay = time.Millisecond
	})
	defer cleanup()

	body := []byte(`{"url":"http://127.0.0.1:1/fromurl.bin","filename":"fromurl.bin","download_local":true,"save":true}`)
	if code, resp := postJSON(t, baseURL+"/api/cloud/download", body); code != http.StatusOK {
		t.Fatalf("创建失败任务: %d %s", code, resp)
	}
	waitFailedTask(t, baseURL)

	page, stop := pageFixture(t)
	defer stop()
	// 只要一个对话框：原生 prompt 若出现，Playwright 会自动 dismiss；这里显式记录以备诊断。
	var promptSeen atomic.Int64
	page.On("dialog", func(d playwright.Dialog) {
		promptSeen.Add(1)
		_ = d.Dismiss()
	})
	// 记录动作请求（含 body）。
	type actReq struct {
		url  string
		body string
	}
	var mu sync.Mutex
	var acts []actReq
	page.On("request", func(r playwright.Request) {
		if r.Method() == http.MethodPost && strings.Contains(r.URL(), "/actions") {
			b, _ := r.PostDataBuffer()
			mu.Lock()
			acts = append(acts, actReq{url: r.URL(), body: string(b)})
			mu.Unlock()
		}
	})

	if _, err := page.Goto(baseURL + "/ui/v2/#/transfer"); err != nil {
		t.Fatalf("打开传输页: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-tasks tr [data-plan-action=retry_from_url]",
		playwright.WaitForSelectorStateVisible, 20000); err != nil {
		t.Fatalf("失败任务未渲染「换链接重试」按钮: %v", err)
	}
	if err := page.Locator("#v2-cs-tasks tr [data-plan-action=retry_from_url]").First().Click(); err != nil {
		t.Fatalf("点换链接重试: %v", err)
	}
	// ① 必须是 v2 对话框（输入框在其中），而不是原生 prompt。
	if err := waitLoc(page, "#v2-confirm-input", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("换链接重试未使用 v2 对话框: %v", err)
	}
	if n := promptSeen.Load(); n != 0 {
		t.Fatalf("仍在用原生 prompt（出现 %d 次）", n)
	}
	// ② 非法链接：本地校验拦住，不提交、对话框不关。
	if err := page.Locator("#v2-confirm-input").Fill("ftp://example.invalid/x.bin"); err != nil {
		t.Fatalf("填非法链接: %v", err)
	}
	if err := page.Locator("#v2-confirm [data-act=ok]").Click(); err != nil {
		t.Fatalf("提交非法链接: %v", err)
	}
	if err := waitLoc(page, "#v2-confirm-err", playwright.WaitForSelectorStateVisible, 3000); err != nil {
		t.Fatalf("非法链接未给出本地校验提示: %v", err)
	}
	mu.Lock()
	n := len(acts)
	mu.Unlock()
	if n != 0 {
		t.Fatalf("非法链接已发出请求（应在本地被拦）: %d", n)
	}
	// ③ 合法链接：提交 ⇒ 恰好一次 POST，body 带该 url。
	const newURL = "https://example.com/s/EXAMPLE-RETRY-FROM-URL-1"
	if err := page.Locator("#v2-confirm-input").Fill(newURL); err != nil {
		t.Fatalf("填合法链接: %v", err)
	}
	if err := page.Locator("#v2-confirm [data-act=ok]").Click(); err != nil {
		t.Fatalf("提交合法链接: %v", err)
	}
	if _, err := page.WaitForFunction(`() => true`, nil,
		playwright.PageWaitForFunctionOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("等待提交: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(acts) != 1 {
		t.Fatalf("应恰好一次动作请求，实际 %d", len(acts))
	}
	if !strings.Contains(acts[0].body, newURL) || !strings.Contains(acts[0].body, "retry_from_url") {
		t.Fatalf("动作请求体不对: %s", acts[0].body)
	}
}
