// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_deep_path_e2e_test.go —— 深层目录 + 超长名字的呈现契约（真实浏览器）。
//
// 缺陷背景（2026-12-10 实测）：
//   ① 20 层目录时面包屑逐段铺开占满整行（窄屏折成 2 行），中间段几乎不会被点；
//   ② 单段超长（96 字符中文 / 100 字符 ASCII）没有折叠、没有悬停全名的途径；
//   ③ ≤760px 卡片模式每格独占一行 ⇒ 一张 6 列卡片 190px 高，一屏只能看 3 个文件。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

// deepPath 20 层路径（每层 3 字符），用于验证折叠而不是「能不能渲染」。
var deepPath = strings.Join([]string{
	"d01", "d02", "d03", "d04", "d05", "d06", "d07", "d08", "d09", "d10",
	"d11", "d12", "d13", "d14", "d15", "d16", "d17", "d18", "d19", "d20",
}, "/")

// longName 96 字符中文名（ValidateFilePath 允许，且会撑爆任何写死的列宽）。
var longName = strings.Repeat("超长目录名称", 8)

func TestV2_DeepPathCrumbsCollapseAndExpand(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	// 26 个文件放在深层目录里；名字都很长（换行 + title 检查用）。
	files := make([]string, 0, 3)
	for i := 1; i <= 3; i++ {
		files = append(files, `{"name":"`+longName+`-`+string(rune('0'+i))+`.txt","size":`+string(rune('1'+i))+
			`,"is_dir":false,"mod_time":1796850000,"checksum":"c`+string(rune('0'+i))+`","volume":"default"}`)
	}
	body := `{"files":[` + strings.Join(files, ",") + `],"total":3}`
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}

	if _, err := page.Goto(baseURL + "/ui/v2/#/files/" + deepPath); err != nil {
		t.Fatalf("打开深层目录: %v", err)
	}
	if err := waitLoc(page, "#v2-crumbs a", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("面包屑未渲染: %v", err)
	}

	// ① 折叠：只保留「全部卷 / … / d19 / d20」，且「…」是按钮 + aria-expanded=false。
	got, err := page.Evaluate(`() => {
		const box = document.getElementById('v2-crumbs');
		const more = box.querySelector('.crumb-more');
		return {
			text: (box.innerText || '').replace(/\s+/g, ' ').trim(),
			links: [...box.querySelectorAll('a')].map((a) => a.textContent.trim()),
			hasMore: !!more,
			expanded: more ? more.getAttribute('aria-expanded') : null,
			label: more ? more.getAttribute('aria-label') : null,
			boxH: box.getBoundingClientRect().height,
		};
	}`, nil)
	if err != nil {
		t.Fatalf("读取面包屑: %v", err)
	}
	m, _ := got.(map[string]interface{})
	links, _ := m["links"].([]interface{})
	if len(links) != 3 { // 全部卷 + d19 + d20
		t.Fatalf("折叠后链接数 = %d，期望 3（全部卷/d19/d20）：%v", len(links), links)
	}
	if m["hasMore"] != true || m["expanded"] != "false" {
		t.Fatalf("折叠按钮缺失或状态不对：%v", m)
	}
	if lbl, _ := m["label"].(string); !strings.Contains(lbl, "18") {
		t.Fatalf("折叠按钮的 aria-label 应说明跳过了 18 层，实际 %q", lbl)
	}
	if h, _ := m["boxH"].(float64); h > 30 {
		t.Fatalf("折叠后面包屑应只占一行（实测高度 %v）", h)
	}

	// ② 展开：点「…」后恢复全部 21 段，且焦点落在第一个被揭示的段上。
	if cerr := page.Locator("#v2-crumbs .crumb-more").Click(); cerr != nil {
		t.Fatalf("点开折叠: %v", cerr)
	}
	if werr := waitEval(page, `() => {
		const box = document.getElementById('v2-crumbs');
		return box.querySelectorAll('a').length === 21 && document.activeElement &&
			document.activeElement.textContent.trim() === 'd01';
	}`); werr != nil {
		n, _ := page.Evaluate(`() => document.getElementById('v2-crumbs').querySelectorAll('a').length`, nil)
		t.Fatalf("展开后应有 21 段且焦点在 d01（实际段数 %v）: %v", n, werr)
	}

	// ③ 长文件名：单元格带 title（可看全名），且不产生横向溢出。
	//    先等行渲染完（批量跑时页面更慢，直接读会拿到 null ⇒ 假红）。
	if lerr := waitLoc(page, "#v2-file-body td.name a", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); lerr != nil {
		t.Fatalf("文件行未渲染: %v", lerr)
	}
	if _, werr := page.WaitForFunction(`() => {
		const a = document.querySelector('#v2-file-body td.name a');
		return !!(a && a.getAttribute('title'));
	}`, nil, playwright.PageWaitForFunctionOptions{Timeout: e2eTimeout()}); werr != nil {
		t.Fatalf("文件名 title 未就绪: %v", werr)
	}
	nameTitle, err := page.Evaluate(`() => {
		const a = document.querySelector('#v2-file-body td.name a');
		return a ? a.getAttribute('title') : null;
	}`, nil)
	if err != nil {
		t.Fatalf("读取文件名 title: %v", err)
	}
	if s, _ := nameTitle.(string); len(s) < len(longName) {
		t.Fatalf("长文件名必须有完整 title，实际 %q", s)
	}
	ov, err := page.Evaluate(`() => document.documentElement.scrollWidth - document.documentElement.clientWidth`, nil)
	if err != nil {
		t.Fatalf("量横向溢出: %v", err)
	}
	if n, ok := ov.(int); ok && n > 0 {
		t.Fatalf("深层长名导致横向溢出 %dpx", n)
	}

	// ④ 抽屉标题：超长名被 ellipsis，但必须带 title（否则用户看不到全名）。
	//    注意：点文件名会打开**预览**（模态），这里要的是行内「详情」按钮。
	if err := waitLoc(page, "#v2-file-body tr button", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("行内按钮未渲染: %v", err)
	}
	if err := page.Locator("#v2-file-body tr button").First().Click(); err != nil {
		t.Fatalf("打开详情抽屉: %v", err)
	}
	if err := waitEval(page, `() => {
		const t = document.getElementById('v2-dr-title');
		return !!(t && t.getAttribute('title') && t.getAttribute('title').length > 40);
	}`); err != nil {
		got, _ := page.Evaluate(`() => (document.getElementById('v2-dr-title') || {}).title`, nil)
		t.Fatalf("抽屉标题必须带完整 title（实际 %v）: %v", got, err)
	}
}

func TestV2_CardsModePacksShortFieldsOnOneRow(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	// 窄屏（≤760）触发卡片化。
	if err := page.SetViewportSize(600, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}

	body := `{"files":[
		{"name":"` + longName + `.mp4","size":1048576,"is_dir":false,"mod_time":1796850000,"checksum":"c1","volume":"default"},
		{"name":"b.mp4","size":2,"is_dir":false,"mod_time":1796850001,"checksum":"c2","volume":"default"}
	],"total":2}`
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("打开文件页: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("文件行未渲染: %v", err)
	}

	// 短字段（卷/大小/时间）必须并排：至少有两格 top 相同且 left 不同。
	// **测量必须放进 `WaitForFunction`（行存在的那一帧）**：`waitLoc` 通过后、`Evaluate`
	// 执行前，卷列表到达会触发一次 `load()`（`files-view.js` 的 `load()` 先清空表体再请求），
	// 此时 `#v2-file-body tr` 短暂为 null ⇒ CI 实测 `Cannot read properties of null (reading 'cells')`
	// （连续两次命中）。返回 null 让 Playwright 自动重试到行真的存在；返回对象则照常断言
	// （布局回归仍会报出）。
	handle, err := page.WaitForFunction(`() => {
		const r = document.querySelector('#v2-file-body tr');
		if (!r || !r.cells || r.cells.length < 3) return null;
		const cells = [...r.cells].map((c) => {
			const b = c.getBoundingClientRect();
			return { cls: c.className, top: Math.round(b.top), left: Math.round(b.left), h: Math.round(b.height) };
		});
		const byTop = {};
		cells.forEach((c) => { byTop[c.top] = (byTop[c.top] || 0) + 1; });
		const packed = Object.values(byTop).some((n) => n >= 3);
		return { cells, packed, rowH: Math.round(r.getBoundingClientRect().height),
			docOverflow: document.documentElement.scrollWidth - document.documentElement.clientWidth };
	}`, nil, playwright.PageWaitForFunctionOptions{Timeout: e2eTimeout()})
	if err != nil {
		t.Fatalf("量卡片布局: %v", err)
	}
	rows, rerr := handle.JSONValue()
	if rerr != nil {
		t.Fatalf("量卡片布局读数: %v", rerr)
	}
	m, _ := rows.(map[string]interface{})
	if m["packed"] != true {
		t.Fatalf("卡片里短字段必须并排（每格独占一行会让卡片高达 190px）：%v", m["cells"])
	}
	if h, ok := m["rowH"].(int); ok && h > 180 {
		t.Fatalf("单张卡片高度 %dpx 过高（多列排布后应显著变小）", h)
	}
	if n, ok := m["docOverflow"].(int); ok && n > 0 {
		t.Fatalf("卡片模式横向溢出 %dpx", n)
	}

	// 长名卡片：名称单元格带 title（卡片里会被折很多行，但悬停可看全）。
	titleVal, err := page.Evaluate(`() => {
		const a = document.querySelector('#v2-file-body td.name a');
		return a ? a.getAttribute('title') : null;
	}`, nil)
	if err != nil {
		t.Fatalf("读取 title: %v", err)
	}
	if s, _ := titleVal.(string); !strings.HasPrefix(s, strings.Repeat("超长目录名称", 2)) {
		t.Fatalf("卡片里的长文件名必须带 title，实际 %q", s)
	}
}
