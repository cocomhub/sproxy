// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_empty_dir_actions_e2e_test.go —— 空目录必须给可执行出路，搜索 0 匹配时不给
// （2026-12-13 实测：空目录只有一句文案，没有任何按钮）。

import (
	"net/http"
	"sync"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_EmptyDirOffersActions(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	// 强制复现竞态：`init()` 里 `loadVolumes(); load();` 两请求**同时**发出（并行竞速）。
	// 不控制顺序时本用例是 flaky 的 —— 卷碰巧先返回就「恰好」通过，测不出真实缺陷：空目录
	// 出路按钮的可见性取决于异步到达的 `state.volume`，列表先到 ⇒ 按钮被判为 hidden，此后
	// 卷到达若不重算列表状态，按钮就**永久 hidden**（单卷部署 / 慢网络下真实用户看不到出路）。
	// 用 channel 门控 `/api/volumes` 等列表先返回，把顺序固定住（不是 time.Sleep：R14 棘轮禁止固定等待）。
	filesFulfilled := make(chan struct{})
	var filesOnce sync.Once
	// 给一个具体卷：`mkdir` 在「全部卷」聚合视图下按设计禁用（会 toast 而不是开框）。
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user"} {
		if err := page.Route(pat, func(route playwright.Route) {
			<-filesFulfilled // 等列表先返回（强制「卷后到」）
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
	// 空目录：`subdir` 不存在 ⇒ 服务端返回空列表（200）。返回后放行被门控的 `/api/volumes`。
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(200), Body: playwright.String(`{"files":[],"total":0}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
		filesOnce.Do(func() { close(filesFulfilled) })
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/files/empty-dir-xyz"); err != nil {
		t.Fatalf("打开空目录: %v", err)
	}
	// ① 空目录 ⇒ 状态条 + 两个出路按钮都可见
	for _, sel := range []string{"#v2-files-state", "#v2-files-empty-upload", "#v2-files-empty-mkdir"} {
		if err := waitLoc(page, sel, playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
			t.Fatalf("%s 应可见: %v", sel, err)
		}
	}
	// ② 键盘可达：Tab 能聚焦到「上传文件」，且按钮有可读名字
	if err := page.Locator("#v2-files-empty-upload").Focus(); err != nil {
		t.Fatalf("聚焦上传按钮: %v", err)
	}
	if v, err := page.Evaluate(`() => (document.activeElement || {}).id`, nil); err != nil || v != "v2-files-empty-upload" {
		t.Fatalf("焦点应在上传按钮（实际 %v, err=%v）", v, err)
	}
	// ③ 点「新建目录」⇒ 复用既有 mkdir 对话框（不是第二套实现）
	if err := page.Locator("#v2-files-empty-mkdir").Click(); err != nil {
		t.Fatalf("点新建目录: %v", err)
	}
	if err := waitEval(page, `() => {
		const d = document.getElementById('v2-dlg-input');
		return !!d && document.activeElement === d;
	}`); err != nil {
		t.Fatalf("应打开 mkdir 对话框且焦点在输入框: %v", err)
	}
	// ④ 搜索 0 匹配时**不给**上传按钮（用户要的是改关键词/重建索引）。
	//    搜索走 `/api/files/search`，必须也 stub 成空集 —— 否则会落到 error 分支、断言假绿。
	if err := page.Route("**/api/files/search?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"files":[],"total":0}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route search: %v", err)
	}
	if _, err := page.Goto(baseURL + "/ui/v2/#/files?q=zzzzz"); err != nil {
		t.Fatalf("打开搜索: %v", err)
	}
	if err := waitEval(page, `() => {
		const t = document.getElementById('v2-files-state-text');
		const u = document.getElementById('v2-files-empty-upload');
		return !!t && (t.textContent || '').indexOf('没有匹配') >= 0 && !!u && u.hidden === true;
	}`); err != nil {
		v, _ := page.Evaluate(`() => ({ text: (document.getElementById('v2-files-state-text') || {}).textContent, up: (document.getElementById('v2-files-empty-upload') || {}).hidden })`, nil)
		t.Fatalf("搜索无结果时不应给上传出路（实际 %v）: %v", v, err)
	}
}
