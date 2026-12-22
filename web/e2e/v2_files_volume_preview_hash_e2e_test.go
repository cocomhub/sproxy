// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_files_volume_preview_hash_e2e_test.go —— 文件页 URL 显式卷 + 直达文件预览（2026-12-22）。
//
// 背景：sdserver 需要生成自包含的 sproxy Web UI 查看链接，不依赖浏览器 localStorage：
//   #/files/<dir>?volume=<卷>&preview=<文件名>
// 验证：
//   1. 深链 `?volume=beta` 覆盖 localStorage 里的 alpha；首个列表请求即带 volume=beta；
//   2. 深链不覆盖用户 localStorage 偏好；
//   3. 目录链接与搜索 hash 保留显式 volume；
//   4. `?preview=<文件名>` 在列表就绪后自动打开预览；
//   5. 手动切卷把新卷写进 URL（`?volume=alpha`）并同步 localStorage。

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

func TestV2_FilesURLVolumeAndPreviewDeepLink(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}
	stubV2Shell(t, page)

	vols := `{"volumes":[{"name":"alpha","type":"local","mode":"rw","capacity":0,"usage":0,"usage_known":true,"state":"healthy"},` +
		`{"name":"beta","type":"local","mode":"rw","capacity":0,"usage":0,"usage_known":true,"state":"healthy"}]}`
	if err := page.Route("**/api/volumes", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(vols),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route volumes: %v", err)
	}
	var fileReqVolumes []string
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		u, _ := url.Parse(route.Request().URL())
		vol := u.Query().Get("volume")
		subdir := u.Query().Get("subdir")
		fileReqVolumes = append(fileReqVolumes, vol+"|"+subdir)
		body := `{"files":[],"total":0}`
		switch {
		case vol == "alpha":
			body = `{"files":[{"name":"alpha-only.txt","size":3,"is_dir":false,"mod_time":1796883958330000000,"checksum":"aaa","volume":"alpha"}],"total":1}`
		case vol == "beta" && strings.Contains(subdir, "child"):
			body = `{"files":[{"name":"nested.txt","size":3,"is_dir":false,"mod_time":1796883958330000000,"checksum":"ccc","volume":"beta"}],"total":1}`
		case vol == "beta":
			body = `{"files":[` +
				`{"name":"child","size":0,"is_dir":true,"mod_time":1796883958330000000,"checksum":"","volume":"beta"},` +
				`{"name":"beta-video.txt","size":3,"is_dir":false,"mod_time":1796883958330000000,"checksum":"bbb","volume":"beta"}` +
				`],"total":2}`
		}
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	if err := page.Route("**/download?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String("abc"),
			Headers: map[string]string{"Content-Type": "text/plain"},
		})
	}); err != nil {
		t.Fatalf("Route download: %v", err)
	}

	// 先让浏览器有旧偏好 alpha，再打开显式 volume=beta 的深链。
	if _, err := page.Goto(baseURL + "/ui/v2/"); err != nil {
		t.Fatalf("打开壳层: %v", err)
	}
	if _, err := page.Evaluate(`() => { try { localStorage.setItem('sproxy_v2_volume', 'alpha'); } catch (e) {} }`, nil); err != nil {
		t.Fatalf("写 localStorage 偏好: %v", err)
	}
	fileReqVolumes = nil
	if _, err := page.Goto(baseURL + "/ui/v2/#/files/sub%2Fdir?volume=beta"); err != nil {
		t.Fatalf("打开卷深链: %v", err)
	}
	if err := waitLoc(page, `#v2-file-body tr[data-name="beta-video.txt"]`, playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("beta 卷文件未渲染: %v", err)
	}
	if werr := waitEval(page, `() => {
		const sel = document.getElementById('v2-volume');
		const dirHref = (document.querySelector('#v2-file-body tr[data-dir="1"] a') || {}).getAttribute
			? document.querySelector('#v2-file-body tr[data-dir="1"] a').getAttribute('href') : '';
		return (sel && sel.value === 'beta') && dirHref.indexOf('volume=beta') >= 0;
	}`); werr != nil {
		m, _ := page.Evaluate(`() => ({
			volume: (document.getElementById('v2-volume') || {}).value,
			dirHref: (document.querySelector('#v2-file-body tr[data-dir="1"] a') || {}).getAttribute
				? document.querySelector('#v2-file-body tr[data-dir="1"] a').getAttribute('href') : ''
		})`, nil)
		t.Fatalf("应选中 beta 且目录链接保留 volume=beta（实际 %v）: %v", m, werr)
	}
	hasBetaReq := false
	for _, v := range fileReqVolumes {
		if strings.HasPrefix(v, "alpha|") {
			t.Fatalf("显式 volume=beta 不应发出 alpha 列表请求: %v", fileReqVolumes)
		}
		if v == "beta|sub/dir" || strings.HasPrefix(v, "beta|sub/dir") {
			hasBetaReq = true
		}
	}
	if !hasBetaReq {
		t.Fatalf("文件列表请求应带 volume=beta 与子目录，实际 %v", fileReqVolumes)
	}
	if saved, _ := page.Evaluate(`() => localStorage.getItem('sproxy_v2_volume')`, nil); saved != "alpha" {
		t.Fatalf("深链不应覆盖用户 localStorage 偏好（实际 %v）", saved)
	}

	// 搜索写入 hash 时保留显式 volume。
	if err := page.Locator("#v2-search").Fill("beta"); err != nil {
		t.Fatalf("填搜索词: %v", err)
	}
	if err := page.Locator("#v2-search").Press("Enter"); err != nil {
		t.Fatalf("提交搜索: %v", err)
	}
	if werr := waitEval(page, `() => {
		const h = location.hash;
		return h.indexOf('volume=beta') >= 0 && h.indexOf('q=beta') >= 0;
	}`); werr != nil {
		m, _ := page.Evaluate(`() => location.hash`, nil)
		t.Fatalf("搜索 hash 应同时保留 volume=beta 与 q（实际 %v）: %v", m, werr)
	}

	// 直达预览深链：列表就绪后自动打开指定文件预览。
	if _, err := page.Evaluate(`() => { location.hash = '#/files/sub%2Fdir?volume=beta&preview=beta-video.txt'; }`, nil); err != nil {
		t.Fatalf("切换预览深链: %v", err)
	}
	if err := waitLoc(page, `#v2-preview:not([hidden])`, playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("预览未自动打开: %v", err)
	}
	if werr := waitEval(page, `() => {
		const t = document.getElementById('v2-pv-title');
		const ov = document.getElementById('v2-preview');
		return !!ov && !ov.hidden && !!t && t.textContent === 'beta-video.txt';
	}`); werr != nil {
		m, _ := page.Evaluate(`() => ({
			hidden: (document.getElementById('v2-preview') || {}).hidden,
			title: (document.getElementById('v2-pv-title') || {}).textContent
		})`, nil)
		t.Fatalf("预览标题应为 beta-video.txt（实际 %v）: %v", m, werr)
	}

	// 手动切卷：关闭预览 → 选 alpha ⇒ URL 写入 volume=alpha，列表加载 alpha 文件。
	if err := page.Locator("#v2-pv-close").Click(); err != nil {
		t.Fatalf("关闭预览: %v", err)
	}
	if _, err := page.Locator("#v2-volume").SelectOption(playwright.SelectOptionValues{Values: playwright.StringSlice("alpha")}); err != nil {
		t.Fatalf("切卷 alpha: %v", err)
	}
	if err := waitLoc(page, `#v2-file-body tr[data-name="alpha-only.txt"]`, playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("切卷后 alpha 文件未渲染: %v", err)
	}
	if werr := waitEval(page, `() => {
		return location.hash.indexOf('volume=alpha') >= 0 &&
			document.getElementById('v2-volume').value === 'alpha' &&
			localStorage.getItem('sproxy_v2_volume') === 'alpha';
	}`); werr != nil {
		m, _ := page.Evaluate(`() => ({ hash: location.hash, vol: document.getElementById('v2-volume').value, saved: localStorage.getItem('sproxy_v2_volume') })`, nil)
		t.Fatalf("手动切卷应同步 URL/选择框/localStorage（实际 %v）: %v", m, werr)
	}
}
