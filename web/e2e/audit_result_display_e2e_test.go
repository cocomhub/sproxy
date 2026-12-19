// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// audit_result_display_e2e_test.go —— 审计「结果」列的判定必须与协议枚举一致（2026-12-04）。
//
// 缺陷：控制台概览的审计汇总表判失败用的是 `'failed'`，而 `pkg/audit` 的失败值是 **`error`**
// ⇒ 真正的失败被渲染成**中性灰**（看起来像没发生），文案还是英文。
//
// 判据：真实入口 + route mock —— `error` 必须显示「失败」且带 `pill-bad`（红色）。

import (
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
)

const e2eAuditBody = `{"events":[
 {"ts":"2026-12-04T10:00:00Z","action":"upload","actor":"alice","volume":"main","object":"a.bin","result":"success","detail":"ok"},
 {"ts":"2026-12-04T10:01:00Z","action":"delete","actor":"alice","volume":"main","object":"b.bin","result":"error","detail":"io 失败"},
 {"ts":"2026-12-04T10:02:00Z","action":"mkdir","actor":"alice","volume":"main","object":"d","result":"denied","detail":"acl"}],
 "total":3,"partial":false}`

// TestAuditResult_ErrorIsRedAndLocalized `error` ⇒ 中文「失败」+ 红色徽标；不得出现英文枚举。
func TestAuditResult_ErrorIsRedAndLocalized(t *testing.T) {
	// sproxy:serial: Playwright 浏览器 fixture 共享页面/路由拦截状态，串行更稳。
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	cacheE2EJSONRoute(t, page, "**/api/audit*", e2eAuditBody)

	cacheE2EOpenConsoleSection(t, page, baseURL, "audit")
	if err := waitLoc(page, "#v2-au-body tr:not([data-loading])", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("等待审计表: %v", err)
	}
	text, err := page.Locator("#v2-au-body").TextContent()
	if err != nil {
		t.Fatalf("读取审计表: %v", err)
	}
	for _, want := range []string{"成功", "失败", "已拒绝"} {
		if !containsAny(text, []string{want}) {
			t.Fatalf("结果列缺中文 %q: %q", want, text)
		}
	}
	for _, raw := range []string{"success", "error", "denied"} {
		if containsAny(text, []string{raw}) {
			t.Fatalf("结果列不得显示枚举值 %q: %q", raw, text)
		}
	}
	// `error` 必须是红色（pill-bad）——旧实现落进中性色，失败看起来像没发生。
	badCount, cerr := page.Locator("#v2-au-body .pill-bad").Count()
	if cerr != nil {
		t.Fatalf("统计 pill-bad: %v", cerr)
	}
	if badCount < 1 {
		t.Fatalf("error 结果必须用 pill-bad 渲染（红色），实际红标数=%d", badCount)
	}
}

const e2eAuditUploadSummaryBody = `{"events":[
 {"ts":"2026-12-19T03:38:51+08:00","action":"upload","actor":"alice","volume":"baidu3","object":"big.bin","result":"success","detail":"volume=baidu3 sink=true","step":"upload","dur_ms":14098,"bytes":67108864,"meta":{"upload_trace":{"version":1,"mode":"simple","status":"completed","total_ms":14098,"bytes":67108864,"bw_bps":4760169,"phases":[{"name":"ingest","start_ms":0,"dur_ms":201,"bytes":67108864},{"name":"route","start_ms":201,"dur_ms":1750},{"name":"write","start_ms":1952,"dur_ms":12145,"bytes":67108864},{"name":"encrypt","start_ms":2132,"dur_ms":703,"bytes":67108864},{"name":"remote_upload","start_ms":3984,"dur_ms":8623,"bytes":60747171},{"name":"verify","start_ms":12993,"dur_ms":689}],"md5":{"status":"pending","total_files":1,"converged_files":0,"first_pass_converged":false,"total_blobs":6,"converged_blobs":5,"pending_blobs":1}}}},
 {"ts":"2026-12-19T03:37:48+08:00","action":"upload","actor":"alice","volume":"baidu3","object":"small.bin","result":"success","detail":"volume=baidu3 sink=true","step":"upload","dur_ms":10660,"bytes":1024,"meta":{"upload_trace":{"version":1,"mode":"simple","status":"completed","total_ms":10660,"bytes":1024,"bw_bps":96,"phases":[{"name":"ingest","start_ms":0,"dur_ms":0,"bytes":1024},{"name":"route","start_ms":0,"dur_ms":1657},{"name":"write","start_ms":1657,"dur_ms":9003,"bytes":1024},{"name":"encrypt","start_ms":1657,"dur_ms":31,"bytes":1024},{"name":"remote_upload","start_ms":2588,"dur_ms":6993,"bytes":1500258},{"name":"verify","start_ms":9960,"dur_ms":343}],"md5":{"status":"converged","total_files":1,"converged_files":1,"first_pass_converged":true,"total_blobs":2,"converged_blobs":2,"pending_blobs":0}}}},
 {"ts":"2026-12-19T00:16:00+08:00","action":"upload","actor":"alice","volume":"baidu3","object":"legacy.bin","result":"success","detail":"volume=baidu3 sink=true"}],
 "total":3,"partial":false,
 "upload_summary":{"total_files":2,"converged_files":1,"first_pass_converged_files":1,"pending_files":1,"total_blobs":8,"converged_blobs":7,"pending_blobs":1,"untracked_files":1}}`

// TestAuditUploadSummary_ShowsTotalAndFirstPassConverged 锁定上传记录可观测视图：
// 汇总卡展示总文件/首次即收敛/待收敛/Blob 收敛；行内可展开阶段瀑布与 MD5 收敛卡；
// 旧记录默认折叠；状态筛选生效；窄屏无横向溢出。
func TestAuditUploadSummary_ShowsTotalAndFirstPassConverged(t *testing.T) {
	// sproxy:serial: Playwright 浏览器 fixture 共享页面/路由拦截状态，串行更稳。
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	cacheE2EJSONRoute(t, page, "**/api/audit*", e2eAuditUploadSummaryBody)
	href := baseURL + "/ui/v2/#/system/audit?action=upload"
	if _, err := page.Goto(href, playwright.PageGotoOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("导航 %s: %v", href, err)
	}
	if err := waitLoc(page, "#v2-au-upload-body tr.au-row", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("上传记录行未渲染: %v", err)
	}

	// 页签：上传记录选中；审计事件未选中。
	if sel, err := page.Locator("#v2-au-tab-upload").GetAttribute("aria-selected"); err != nil || sel != "true" {
		t.Fatalf("上传记录页签应选中: %q err=%v", sel, err)
	}
	if sel, err := page.Locator("#v2-au-tab-audit").GetAttribute("aria-selected"); err != nil || sel != "false" {
		t.Fatalf("审计事件页签不应选中: %q err=%v", sel, err)
	}
	if hidden, err := page.Locator("#v2-au-action").IsHidden(); err != nil || !hidden {
		t.Fatalf("上传视图应隐藏动作输入: hidden=%v err=%v", hidden, err)
	}
	if hidden, err := page.Locator("#v2-au-q").IsHidden(); err != nil || hidden {
		t.Fatalf("上传视图应显示搜索框: hidden=%v err=%v", hidden, err)
	}

	// 汇总卡：总文件/已收敛/首次即收敛/待收敛/Blob 收敛。
	for _, check := range []struct{ sel, want string }{
		{"#v2-au-kpi-total", "2"},
		{"#v2-au-kpi-converged", "1"},
		{"#v2-au-kpi-converged-den", "/ 2 文件"},
		{"#v2-au-kpi-converged-sub", "首次上传即收敛 1"},
		{"#v2-au-kpi-pending", "1"},
		{"#v2-au-kpi-blobs", "7"},
		{"#v2-au-kpi-blobs-den", "/ 8"},
		{"#v2-au-kpi-pending-sub", "1 个 blob 等待后台复查"},
	} {
		waitTextVisible(t, page, check.sel, check.want, 8000)
	}
	if n, err := page.Locator("#v2-au-kpi-blobbar .au-blob-mini-ok").Count(); err != nil || n != 7 {
		t.Fatalf("Blob 条应收敛段 7，实际 %d err=%v", n, err)
	}
	if n, err := page.Locator("#v2-au-kpi-blobbar .au-blob-mini-miss").Count(); err != nil || n != 1 {
		t.Fatalf("Blob 条应待收敛段 1，实际 %d err=%v", n, err)
	}

	// 行：2 条可观测；首次即收敛/待收敛 pill；旧记录默认不显示。
	if n, _ := page.Locator("#v2-au-upload-body tr.au-row").Count(); n != 2 {
		t.Fatalf("默认应只显示 2 条可观测记录，实际 %d", n)
	}
	bodyText, readErr := page.Locator("#v2-au-upload-body").InnerText()
	if readErr != nil {
		t.Fatalf("读取上传列表: %v", readErr)
	}
	for _, want := range []string{"big.bin", "small.bin", "首次即收敛", "待收敛", "blob 5/6 · 待 1"} {
		if !containsAny(bodyText, []string{want}) {
			t.Fatalf("列表缺少 %q: %q", want, bodyText)
		}
	}
	waitTextVisible(t, page, "#v2-au-legacy-note", "另有 1 条旧版上传记录", 5000)

	// 展开待收敛行：分层阶段瀑布 + MD5 收敛卡 + 问题中心深链。
	if err := page.Locator("#v2-au-upload-body tr.au-row").First().Locator("[data-au-toggle]").Click(); err != nil {
		t.Fatalf("展开待收敛行: %v", err)
	}
	if err := waitLoc(page, ".au-detail-row", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("详情未展开: %v", err)
	}
	detailText, detailErr := page.Locator(".au-detail-row").InnerText()
	if detailErr != nil {
		t.Fatalf("读取详情: %v", detailErr)
	}
	for _, want := range []string{"阶段瀑布", "内容到达", "写入内核", "加密", "远端上传", "写后校验", "MD5 收敛", "待收敛", "待收敛 blob", "问题中心"} {
		if !containsAny(detailText, []string{want}) {
			t.Fatalf("详情缺少 %q: %q", want, detailText)
		}
	}
	waitTextVisible(t, page, ".au-md-big", "/ 6 blob 已收敛", 5000)
	if got, err := page.Locator(".au-md-big .au-md-big-num").TextContent(); err != nil || got != "5" {
		t.Fatalf("MD5 收敛数应为 5，实际 %q err=%v", got, err)
	}
	if n, _ := page.Locator(".au-detail-row .au-wf-row").Count(); n != 6 {
		t.Fatalf("瀑布应展示 6 个阶段（含 3 个 write 子阶段），实际 %d", n)
	}

	// 筛选：首次即收敛 ⇒ 1 行；全部 ⇒ 2 行；显示旧记录 ⇒ 含 legacy 行。
	if err := page.Locator(".au-filter-chip[data-au-kind=\"first\"]").Click(); err != nil {
		t.Fatalf("点首次即收敛筛选: %v", err)
	}
	if n, _ := page.Locator("#v2-au-upload-body tr.au-row").Count(); n != 1 {
		t.Fatalf("首次即收敛筛选应 1 行，实际 %d", n)
	}
	if err := page.Locator(".au-filter-chip[data-au-kind=\"all\"]").Click(); err != nil {
		t.Fatalf("点全部筛选: %v", err)
	}
	if err := page.Locator("#v2-au-show-legacy").Check(); err != nil {
		t.Fatalf("勾选显示旧记录: %v", err)
	}
	if n, _ := page.Locator("#v2-au-upload-body tr.au-legacy").Count(); n != 1 {
		t.Fatalf("显示旧记录后应出现 1 条 legacy 行，实际 %d", n)
	}

	// 展开首次即收敛行（第二行 small.bin）验证无需复查提示。
	if err := page.Locator("#v2-au-upload-body tr.au-row").Filter(playwright.LocatorFilterOptions{HasText: "small.bin"}).Locator("[data-au-toggle]").Click(); err != nil {
		t.Fatalf("展开首次即收敛行: %v", err)
	}
	waitTextVisible(t, page, `#v2-au-upload-body tr.au-row:has-text("small.bin") + tr.au-detail-row`, "首次上传即收敛，无需后台复查。", 5000)

	// 窄屏：上传表格与详情不得产生页面横向溢出。
	if err := page.SetViewportSize(430, 900); err != nil {
		t.Fatalf("设置窄屏: %v", err)
	}
	overflow, err := page.Evaluate(`() => {
		const de = document.documentElement;
		const t = document.querySelector('.au-upload-table');
		const doc = de.scrollWidth - de.clientWidth;
		const table = t ? t.scrollWidth - t.clientWidth : 0;
		return doc > 1 || table > 1 ? (doc + '/' + table) : '';
	}`, nil)
	if err != nil {
		t.Fatalf("检查窄屏横向溢出: %v", err)
	}
	if s, ok := overflow.(string); ok && s != "" {
		t.Fatalf("430px 窄屏横向溢出 doc/table=%s（操作列宽度必须容下按钮+padding）", s)
	}
	cellOverflow, err := page.Evaluate(`() => {
		const td = document.querySelector('#v2-au-upload-body tr.au-row td.au-col-act');
		if (!td) return 'missing';
		const btn = td.querySelector('button');
		const cs = getComputedStyle(td);
		const need = (btn ? btn.offsetWidth : 0) + parseFloat(cs.paddingLeft) + parseFloat(cs.paddingRight);
		return td.clientWidth + 1 < need ? (td.clientWidth + ' < ' + need) : '';
	}`, nil)
	if err != nil {
		t.Fatalf("检查操作列宽度: %v", err)
	}
	if s, ok := cellOverflow.(string); ok && s != "" {
		t.Fatalf("430px 窄屏操作列容不下按钮+padding: %s", s)
	}
}

const e2eAuditZeroBlobBody = `{"events":[
 {"ts":"2026-12-19T05:00:00+08:00","action":"upload","actor":"alice","volume":"mydisk","object":"zero.bin","result":"success","detail":"volume=mydisk sink=true","step":"upload","dur_ms":1000,"bytes":0,"meta":{"upload_trace":{"version":1,"mode":"simple","status":"completed","total_ms":1000,"bytes":0,"phases":[{"name":"ingest","start_ms":0,"dur_ms":0,"bytes":0},{"name":"write","start_ms":0,"dur_ms":900,"bytes":0}],"md5":{"status":"converged","total_files":1,"converged_files":1,"first_pass_converged":true,"total_blobs":0,"converged_blobs":0,"pending_blobs":0}}}}],
 "total":1,"partial":false,
 "upload_summary":{"total_files":1,"converged_files":1,"first_pass_converged_files":1,"pending_files":0,"total_blobs":0,"converged_blobs":0,"pending_blobs":0,"untracked_files":0}}`

// TestAuditUploadZeroBlobDisplay_NoZeroSlashZero 锁定无数据分块文件（0B/raw）：
// 不得呈现「0 / 0 blob」/「blob 0/0」误导文案，KPI/行/展开面板统一显示无数据分块。
func TestAuditUploadZeroBlobDisplay_NoZeroSlashZero(t *testing.T) {
	// sproxy:serial: Playwright 浏览器 fixture 共享页面/路由拦截状态，串行更稳。
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	cacheE2EJSONRoute(t, page, "**/api/audit*", e2eAuditZeroBlobBody)
	href := baseURL + "/ui/v2/#/system/audit?action=upload"
	if _, err := page.Goto(href, playwright.PageGotoOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("导航 %s: %v", href, err)
	}
	if err := waitLoc(page, "#v2-au-upload-body tr.au-row", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("上传记录行未渲染: %v", err)
	}
	for _, check := range []struct{ sel, want string }{
		{"#v2-au-kpi-blobs", "—"},
		{"#v2-au-kpi-blobs-sub", "无数据分块（文件级校验）"},
	} {
		waitTextVisible(t, page, check.sel, check.want, 8000)
	}
	if n, err := page.Locator("#v2-au-kpi-blobbar > *").Count(); err != nil || n != 0 {
		t.Fatalf("无数据分块时汇总条应无分段，实际 %d err=%v", n, err)
	}
	rowText, rowErr := page.Locator("#v2-au-upload-body tr.au-row").First().InnerText()
	if rowErr != nil {
		t.Fatalf("读取行: %v", rowErr)
	}
	if !strings.Contains(rowText, "无数据分块") {
		t.Fatalf("行收起态应显示「无数据分块」: %q", rowText)
	}
	if strings.Contains(rowText, "blob 0/0") || strings.Contains(rowText, "0 / 0 blob") {
		t.Fatalf("行不应出现 0/0 blob 文案: %q", rowText)
	}
	if err := page.Locator("#v2-au-upload-body tr.au-row").First().Locator("[data-au-toggle]").Click(); err != nil {
		t.Fatalf("展开行: %v", err)
	}
	waitTextVisible(t, page, ".au-detail-row .au-md-big", "无数据分块（文件级校验）", 5000)
	detailText, detailErr := page.Locator(".au-detail-row").First().InnerText()
	if detailErr != nil {
		t.Fatalf("读取展开详情: %v", detailErr)
	}
	if strings.Contains(detailText, "0 blob 已收敛") || strings.Contains(detailText, "blob 0/0") {
		t.Fatalf("展开面板不应出现 0/0 blob 文案: %q", detailText)
	}
	if n, _ := page.Locator(".au-detail-row .au-blob-bar").Count(); n != 0 {
		t.Fatalf("无数据分块时不应渲染空 blob 进度条，实际 %d", n)
	}
}

// TestAuditUploadView_EnglishNoChinese 锁定上传可观测视图英文模式：文本与
// aria-label/title/placeholder 都不得残留中文（含静态脚注与动态阶段/MD5 文案）。
func TestAuditUploadView_EnglishNoChinese(t *testing.T) {
	// sproxy:serial: Playwright 浏览器 fixture 共享页面/路由拦截状态，串行更稳。
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	cacheE2EJSONRoute(t, page, "**/api/audit*", e2eAuditUploadSummaryBody)
	if _, err := page.Goto(baseURL+"/ui/v2/", playwright.PageGotoOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("打开首页: %v", err)
	}
	if _, err := page.Evaluate(`() => localStorage.setItem('sproxy_v2_lang', 'en')`, nil); err != nil {
		t.Fatalf("设置英文语言: %v", err)
	}
	href := baseURL + "/ui/v2/#/system/audit?action=upload"
	if _, err := page.Goto(href, playwright.PageGotoOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("导航 %s: %v", href, err)
	}
	if _, err := page.Reload(playwright.PageReloadOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("刷新: %v", err)
	}
	if err := waitLoc(page, "#v2-au-upload-body tr.au-row", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("上传记录行未渲染: %v", err)
	}
	if err := page.Locator("#v2-au-upload-body tr.au-row [data-au-toggle]").First().Click(); err != nil {
		t.Fatalf("展开详情: %v", err)
	}
	if err := waitLoc(page, ".au-detail-row", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("详情未展开: %v", err)
	}
	probe := `() => {
		const pane = document.querySelector('#v2-au-upload-panel');
		const cjk = /[\u4e00-\u9fa5]/;
		const text = pane.innerText;
		const badText = text.split('\n').filter((l) => cjk.test(l)).slice(0, 10);
		const badAttrs = Array.from(pane.querySelectorAll('[aria-label],[title],[placeholder]'))
			.map((el) => el.getAttribute('aria-label') + '|' + el.getAttribute('title') + '|' + el.getAttribute('placeholder'))
			.filter((s) => cjk.test(s)).slice(0, 10);
		return { badText, badAttrs };
	}`
	res, err := page.Evaluate(probe, nil)
	if err != nil {
		t.Fatalf("检查英文残留: %v", err)
	}
	m, ok := res.(map[string]interface{})
	if !ok {
		t.Fatalf("检查结果类型异常: %T", res)
	}
	for _, key := range []string{"badText", "badAttrs"} {
		if arr, ok := m[key].([]interface{}); ok && len(arr) > 0 {
			t.Fatalf("英文模式仍有中文 %s: %v", key, arr)
		}
	}
}
