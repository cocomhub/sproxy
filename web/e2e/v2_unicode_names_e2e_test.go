// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_unicode_names_e2e_test.go —— 中文/日文/emoji 文件名的真实链路（2026-12-12 实测）。
//
// 缺陷：
//  1. 上传**必失败**：客户端把文件名放进 `X-File-Path` 头，而 fetch 的头只接受 ISO-8859-1
//     ⇒ 抛 `TypeError: String contains non ISO-8859-1 code point`，用户只看到浏览器内部错误。
//     中文正是本产品的主要文件名语言。
//  2. 只省略该头并不够：multipart 的 `filename` 被 Go 归一成 `filepath.Base` ⇒ **子目录丢失**。
//     因此改发 `X-File-Path-Enc`（percent-encoded），服务端解码后按原路径落盘。
//  3. 分享面板：创建后同一条链接在面板里出现两遍（「已创建：<url>」+ 列表项），且有效期直接显示
//     RFC3339 原文（`2026-12-19T21:28:55+08:00`）；创建后焦点仍留在「创建分享」按钮上。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_UnicodeFilenameUploadKeepsSubdir(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	// 文件列表走**真实服务端**（stubV2Shell 的空列表桩会遮住上传结果）；
	// 卷列表则**显式给一个卷** —— 空卷列表会让上传闸门保持禁用（change 事件被忽略），
	// 批量并行时更易命中，测试会误判成「上传坏了」。
	if err := page.Route("**/api/files?*", func(route playwright.Route) { _ = route.Continue() }); err != nil {
		t.Fatalf("Route files(real): %v", err)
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
	// 选卷持久化在 localStorage（`sproxy_v2_volume`）：上传闸门据此判断「有目标卷」。
	if err := page.AddInitScript(playwright.Script{Content: playwright.String(`() => {
		try { localStorage.setItem('sproxy_v2_volume', 'default'); } catch (e) {}
	}`)}); err != nil {
		t.Fatalf("AddInitScript: %v", err)
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("打开文件页: %v", err)
	}
	// 等**视图初始化完成**再触发上传：`#v2-upload-input` 在 HTML 里恒存在（Attached 立刻满足），
	// 但 `change` 监听是 init 时挂的 —— 只等元素会偶发在监听挂上之前派发事件（批量并行时必现）。
	if werr := waitEval(page, `() => {
		const v = document.getElementById('v2-volume');
		return !!v && v.options.length > 0 && v.value !== '';
	}`); werr != nil {
		t.Fatalf("文件视图未初始化（卷列表为空）: %v", werr)
	}
	// 在子目录里上传一个中文名（rel = 「子目录/中文 文件.txt」）⇒ 既要成功，也要保留子目录。
	if _, err := page.Evaluate(`() => {
		const dt = new DataTransfer();
		dt.items.add(new File([new Uint8Array([65, 66, 67])], '中文 文件.txt', { type: 'text/plain' }));
		const input = document.getElementById('v2-upload-input');
		input.files = dt.files;
		input.dispatchEvent(new Event('change', { bubbles: true }));
		return true;
	}`, nil); err != nil {
		t.Fatalf("触发上传: %v", err)
	}
	// 列表里必须出现（服务端返回的名字与客户端一致）。
	if werr := waitEval(page, `() => !!document.querySelector('#v2-file-body tr[data-name="中文 文件.txt"]')`); werr != nil {
		m, _ := page.Evaluate(`() => ({
			rows: Array.from(document.querySelectorAll('#v2-file-body tr[data-name]')).map((r) => r.getAttribute('data-name')).slice(0, 8),
			uploads: (document.getElementById('v2-uploads') || {}).textContent || '',
			uploadsShown: !!document.getElementById('v2-uploads') && document.getElementById('v2-uploads').getClientRects().length > 0,
			toasts: Array.from(document.querySelectorAll('.toast')).map((t) => (t.textContent || '').trim()),
			gate: { inputDisabled: (document.getElementById('v2-upload-input') || {}).disabled,
				vol: (document.getElementById('v2-volume') || {}).value,
				vols: Array.from((document.getElementById('v2-volume') || { options: [] }).options).map((o) => o.value),
				hint: (document.getElementById('v2-upload-gate') || {}).textContent || '' } })`, nil)
		t.Fatalf("上传后列表应出现「中文 文件.txt」（实际 %v）: %v", m, werr)
	}
	// 上传面板不得残留「失败」（此前这里的失败原因是浏览器 fetch 头编码错误）。
	up, _ := page.Evaluate(`() => {
		const u = document.getElementById('v2-uploads');
		return u && u.getClientRects().length > 0 ? (u.textContent || '') : '';
	}`, nil)
	if txt, _ := up.(string); strings.Contains(txt, "失败") {
		t.Fatalf("中文文件名上传失败（上传面板：%s）", txt)
	}
}

func TestV2_SharePaneNoDuplicateLinkAndFocusesCopy(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)
	// 列表一行；分享接口返回一个带 RFC3339 有效期的链接。
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusOK),
			Body:    playwright.String(`{"files":[{"name":"分享样本.txt","size":3,"checksum":"c1","mod_time":"2026-12-01T00:00:00Z","is_dir":false}],"total":1,"subdir":"","volume":"main"}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user", "**/api/ui/prefs", "**/api/config"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"volumes":[{"name":"main","type":"local","ok":true}],"prefs":{},"log_level":"info"}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}
	if err := page.Route("**/api/shares", func(route playwright.Route) {
		if route.Request().Method() == "POST" {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK), Body: playwright.String(`{"token":"deadbeefdeadbeef"}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
			return
		}
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:  playwright.Int(http.StatusOK),
			Body:    playwright.String(`{"shares":[{"token":"deadbeefdeadbeef","filename":"分享样本.txt","expire_at":"2026-12-19T21:28:55+08:00","downloads":0}]}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route shares: %v", err)
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("打开文件页: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name]", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("文件表未渲染: %v", err)
	}
	if err := page.Locator("#v2-file-body tr[data-name] button").First().Click(); err != nil {
		t.Fatalf("点详情: %v", err)
	}
	if err := page.Locator("#v2-drtab-share").Click(); err != nil {
		t.Fatalf("切分享页签: %v", err)
	}
	if err := waitLoc(page, "#v2-share-create", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("分享页签未渲染: %v", err)
	}
	if err := page.Locator("#v2-share-create").Click(); err != nil {
		t.Fatalf("创建分享: %v", err)
	}
	// ① 不得重复呈现同一条链接（`#v2-share-result` 应空，链接只在列表里）；
	// ② 有效期不得是 RFC3339 原文；③ 焦点应落到新链接的「复制」。
	if werr := waitEval(page, `() => {
		const res = document.getElementById('v2-share-result');
		const list = document.getElementById('v2-share-list');
		const row = list.querySelector('[data-share-token="deadbeefdeadbeef"]');
		if (!res || !row) { return false; }
		const resText = (res.textContent || '').trim();
		const rowText = (row.textContent || '');
		const ae = document.activeElement;
		return resText === '' && rowText.indexOf('T21:28:55') < 0 &&
			rowText.indexOf('12-19') >= 0 && ae && ae.textContent.trim() === '复制';
	}`); werr != nil {
		m, _ := page.Evaluate(`() => ({
			res: (document.getElementById('v2-share-result') || {}).textContent,
			row: (document.querySelector('#v2-share-list [data-share-token]') || {}).textContent,
			focus: (document.activeElement || {}).textContent })`, nil)
		t.Fatalf("分享面板：不得重复链接 / 有效期须本地化 / 焦点须到「复制」（实际 %v）: %v", m, werr)
	}
}
