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
 {"ts":"2026-12-04T10:00:00Z","action":"upload","actor":"alice","volume":"main","object":"a.bin","result":"success","detail":"volume=main","step":"upload","dur_ms":1200,"bytes":1024,"meta":{"upload_trace":{"version":1,"mode":"simple","status":"completed","total_ms":1200,"phases":[{"name":"write","start_ms":0,"dur_ms":1000}],"md5":{"status":"converged","total_files":1,"converged_files":1,"first_pass_converged":true}}}}],
 "total":1,"partial":false,
 "upload_summary":{"total_files":3,"converged_files":2,"first_pass_converged_files":1,"pending_files":1,"total_blobs":5,"converged_blobs":3,"pending_blobs":2}}`

// TestAuditUploadSummary_ShowsTotalAndFirstPassConverged 锁定上传记录聚合必须展示总文件数/收敛数，
// 且「首次上传即收敛」单独体现（不能只显示后台待复查项）。
func TestAuditUploadSummary_ShowsTotalAndFirstPassConverged(t *testing.T) {
	// sproxy:serial: Playwright 浏览器 fixture 共享页面/路由拦截状态，串行更稳。
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	cacheE2EJSONRoute(t, page, "**/api/audit*", e2eAuditUploadSummaryBody)
	cacheE2EOpenConsoleSection(t, page, baseURL, "audit")
	if err := waitLoc(page, "#v2-au-upload-summary", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("上传记录聚合未显示: %v", err)
	}
	text, err := page.Locator("#v2-au-upload-summary").TextContent()
	if err != nil {
		t.Fatalf("读取上传聚合: %v", err)
	}
	for _, want := range []string{"共 3 个文件", "已收敛 2", "首次上传即收敛 1", "待收敛 1"} {
		if !containsAny(text, []string{want}) {
			t.Fatalf("上传聚合缺少 %q: %q", want, text)
		}
	}
}
