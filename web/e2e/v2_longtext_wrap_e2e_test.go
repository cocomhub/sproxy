// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_longtext_wrap_e2e_test.go —— 「长文本适配容器宽度，不产生横向滚动」的回归锁定。
//
// 缺陷背景（2026-12-11 真实浏览器实测）：
//   · 事项表里云下载失败事项的路径是**整条 URL**（204 字符无空格）⇒ 表格 2038px（容器 1082），
//     控制台出现横向滚动条；动作列被推到屏幕外，路径列反被压到 223px，一行事项 312px 高。
//   · 预览标题 127 字符文件名在 1400px 下被裁掉 158px 且没有 title（全名无处可看）。
//
// 判据：`documentElement` 与**承载长文本的容器**都满足 scrollWidth <= clientWidth + 1，
// 且动作按钮右边缘落在视口内（不被推出屏幕）。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

const longURL = "https://example.com/longurlsegment0longurlsegment0longurlsegment0longurlsegment0longurlsegment0" +
	"longurlsegment0longurlsegment0longurlsegment0longurlsegment0longurlsegment0longurlsegment0.bin"

// ovfProbe 返回页面级横向溢出与「最宽的元素」信息（用于失败诊断）。
const ovfProbe = `() => {
	const de = document.documentElement;
	const bad = [];
	const all = document.querySelectorAll('*');
	for (let i = 0; i < all.length; i++) {
		const el = all[i];
		if (!el.getClientRects().length) { continue; }
		const cls = typeof el.className === 'string' ? el.className : '';
		if (cls.indexOf('sr-only') >= 0 || cls.indexOf('json') >= 0) { continue; }
		const over = el.scrollWidth - el.clientWidth;
		if (over > 1) { bad.push({ over: over, tag: el.tagName, cls: cls.slice(0, 40), txt: (el.textContent || '').trim().slice(0, 40) }); }
	}
	bad.sort((a, b) => b.over - a.over);
	return { docOverflow: de.scrollWidth - de.clientWidth, viewport: window.innerWidth, bad: bad.slice(0, 5) };
}`

func TestV2_LongTextDoesNotCauseHorizontalScroll(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(1400, 900); err != nil {
		t.Fatalf("设置视口: %v", err)
	}

	longName := "LONGTEXT_" + strings.Repeat("A", 110) + "_end.txt"
	// 事项：长 URL（无空格）+ 长说明（160 字符）。
	issues := `{"items":[{"id":"i1","kind":"cloud_download_failed","volume":"cloud","path":"` + longURL + `",` +
		`"detail":"` + strings.Repeat("校验失败：远端与本地不一致（第 1 段）", 6) + `","attempts":3,"occurrences":9,` +
		`"retryable":false,"status":"needs_human","first_seen":"2026-12-01T00:00:00Z","last_seen":"2026-12-10T00:00:00Z"}],"total":1}`
	if err := page.Route("**/api/issues?**", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(issues),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route issues: %v", err)
	}

	// ① 事项页：容器与文档都不得横向溢出，且动作按钮右边缘在视口内。
	if _, err := page.Goto(baseURL + "/ui/v2/#/console/issues"); err != nil {
		t.Fatalf("打开事项页: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-issues tr td.ipath", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("事项行未渲染: %v", err)
	}
	if werr := waitEval(page, `() => {
		const p = (`+ovfProbe+`)();
		const cell = document.querySelector('#v2-cs-issues tr td.ipath');
		const table = cell && cell.closest('table');
		const btn = document.querySelector('#v2-cs-issues tr td.actions button:last-child');
		const inView = btn && btn.getBoundingClientRect().right <= window.innerWidth + 1;
		return p.docOverflow === 0 && !!table && table.scrollWidth <= table.clientWidth + 1 && inView;
	}`); werr != nil {
		m, _ := page.Evaluate(`() => { const p = (`+ovfProbe+`)(); const cell = document.querySelector('#v2-cs-issues tr td.ipath'); const t = cell && cell.closest('table'); const b = document.querySelector('#v2-cs-issues tr td.actions button:last-child'); return { probe: p, table: t && { w: t.clientWidth, sw: t.scrollWidth }, btnRight: b && Math.round(b.getBoundingClientRect().right) }; }`, nil)
		t.Fatalf("事项页出现横向溢出（实际 %v）: %v", m, werr)
	}
	// 说明行必须被限制行数（3 行）而不是把行撑到 300px+。
	if werr := waitEval(page, `() => {
		const d = document.querySelector('#v2-cs-issues tr td.ipath .ipath-detail');
		if (!d) { return false; }
		const row = d.closest('tr');
		return !!d.getAttribute('title') && row.getBoundingClientRect().height < 260;
	}`); werr != nil {
		m, _ := page.Evaluate(`() => { const d = document.querySelector('#v2-cs-issues tr td.ipath .ipath-detail'); const row = d && d.closest('tr'); return { hasTitle: !!(d && d.getAttribute('title')), rowH: row && Math.round(row.getBoundingClientRect().height) }; }`, nil)
		t.Fatalf("说明应限制 3 行且带 title（实际 %v）: %v", m, werr)
	}

	// ② 文件表：超长文件名（无空格）不得撑宽表格。
	files := `{"files":[{"name":"` + longName + `","size":3,"checksum":"aa","mod_time":1796883958330000000,"is_dir":false,"volume":"main"}],"total":1}`
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(files),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	for _, pat := range []string{"**/api/volumes", "**/api/volumes/user", "**/api/ui/prefs", "**/api/stats"} {
		if err := page.Route(pat, func(route playwright.Route) {
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"volumes":[{"name":"main","type":"local","mode":"deny"}],"prefs":{},"stats":{}}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		}); err != nil {
			t.Fatalf("Route %s: %v", pat, err)
		}
	}
	if _, err := page.Goto(baseURL + "/ui/v2/#/files"); err != nil {
		t.Fatalf("打开文件页: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name]", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("文件行未渲染: %v", err)
	}
	if werr := waitEval(page, `() => {
		const p = (`+ovfProbe+`)();
		const t = document.querySelector('#v2-file-body').closest('table');
		return p.docOverflow === 0 && t.scrollWidth <= t.clientWidth + 1;
	}`); werr != nil {
		m, _ := page.Evaluate(`() => { const p = (`+ovfProbe+`)(); const t = document.querySelector('#v2-file-body').closest('table'); return { probe: p, table: { w: t.clientWidth, sw: t.scrollWidth } }; }`, nil)
		t.Fatalf("文件表被长文件名撑宽（实际 %v）: %v", m, werr)
	}

	// ③ 预览标题：换行显示（scrollWidth 不超），且带 title 可看全名。
	if _, err := page.Evaluate(`() => { const a = document.querySelector('#v2-file-body a[data-preview]'); a.focus(); a.click(); return true; }`, nil); err != nil {
		t.Fatalf("打开预览: %v", err)
	}
	if werr := waitEval(page, `() => {
		const t = document.getElementById('v2-pv-title');
		const pv = document.getElementById('v2-preview');
		return pv && !pv.hidden && t && t.getAttribute('title') === t.textContent &&
			t.scrollWidth <= t.clientWidth + 1 && getComputedStyle(t).whiteSpace !== 'nowrap';
	}`); werr != nil {
		_ = werr
		m, _ := page.Evaluate(`() => { const t = document.getElementById('v2-pv-title'); return { ws: getComputedStyle(t).whiteSpace, w: t.clientWidth, sw: t.scrollWidth, hasTitle: !!t.getAttribute('title'), h: Math.round(t.getBoundingClientRect().height) }; }`, nil)
		t.Fatalf("预览标题应换行且带 title（实际 %v）: %v", m, werr)
	}
	// 两个关闭按钮都必须可点：长文件名会把头部「关闭 ✕」推到最右，若与浮动 ✕ 重叠就点不到
	// （实测 127 字符名时 elementFromPoint 命中的是浮动按钮）。
	if werr := waitEval(page, `() => {
		const hit = (id) => {
			const e = document.getElementById(id);
			if (!e || e.hidden) { return false; }
			const r = e.getBoundingClientRect();
			const top = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
			return top === e || e.contains(top);
		};
		return hit('v2-pv-close') && hit('v2-pv-float-close');
	}`); werr != nil {
		m, _ := page.Evaluate(`() => {
			const hit = (id) => {
				const e = document.getElementById(id);
				const r = e.getBoundingClientRect();
				const top = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
				return { id: id, top: top && (top.id || top.tagName), x: Math.round(r.x) };
			};
			return { close: hit('v2-pv-close'), float: hit('v2-pv-float-close') };
		}`, nil)
		t.Fatalf("两个关闭按钮都必须可点（实际 %v）: %v", m, werr)
	}
}

func TestV2_LongTextFitsNarrowViewport(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()
	if err := page.SetViewportSize(500, 800); err != nil {
		t.Fatalf("设置窄视口: %v", err)
	}

	issues := `{"items":[{"id":"i1","kind":"cloud_download_failed","volume":"cloud","path":"` + longURL + `",` +
		`"detail":"` + strings.Repeat("校验失败：远端与本地不一致", 10) + `","attempts":0,"retryable":false,` +
		`"status":"needs_human","first_seen":"2026-12-01T00:00:00Z","last_seen":"2026-12-10T00:00:00Z"}],"total":1}`
	if err := page.Route("**/api/issues?**", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(issues),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route issues: %v", err)
	}
	if _, err := page.Goto(baseURL + "/ui/v2/#/console/issues"); err != nil {
		t.Fatalf("打开事项页: %v", err)
	}
	if err := waitLoc(page, "#v2-cs-issues tr td.ipath", playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("事项行未渲染: %v", err)
	}
	// 窄屏（卡片化）：路径跨整行、文档不横向溢出、勾选框命中区不溢出格子。
	if werr := waitEval(page, `() => {
		const p = (`+ovfProbe+`)();
		const cell = document.querySelector('#v2-cs-issues tr td.ipath');
		const row = cell && cell.closest('tr');
		const span = cell && row && Math.abs(cell.getBoundingClientRect().width - row.getBoundingClientRect().width);
		return p.docOverflow === 0 && span < 40 && p.bad.length === 0;
	}`); werr != nil {
		m, _ := page.Evaluate(`() => { const p = (`+ovfProbe+`)(); const cell = document.querySelector('#v2-cs-issues tr td.ipath'); const row = cell && cell.closest('tr'); return { probe: p, cellW: cell && Math.round(cell.getBoundingClientRect().width), rowW: row && Math.round(row.getBoundingClientRect().width) }; }`, nil)
		t.Fatalf("窄屏长文本溢出（实际 %v）: %v", m, werr)
	}
}
