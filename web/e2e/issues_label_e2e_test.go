// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// issues_label_e2e_test.go —— 控制台事项表的**枚举必须翻成中文**（2026-12-04 审计）。
//
// 缺陷：`kind`/`status` 是协议枚举（`blob_chunk_missing`、`needs_human`），表格此前原样显示，
// 等于把内部词汇给用户看。
//
// 判据：真实入口（控制台 → 待处理事项分区）+ route mock 断言中文标签，且**不得出现机器值**。

import (
	"testing"

	"github.com/mxschmitt/playwright-go"
)

const e2eIssuesBody = `{"items":[
 {"id":"I-1","kind":"blob_chunk_missing","status":"needs_human","volume":"main","path":"a/b.bin",
  "detail":"缺失 2 个分块","attempts":3,"retryable":false,"last_seen":"2026-12-04T10:00:00Z"},
 {"id":"I-2","kind":"upload_failed","status":"retrying","volume":"main","path":"c/d.bin",
  "detail":"远端 500","attempts":1,"retryable":true,"last_seen":"2026-12-04T09:00:00Z"}],
 "total":2,"truncated":false}`

// TestIssuesTable_EnumsAreLocalized 事项表的类型/状态列显示中文，机器值不外泄。
func TestIssuesTable_EnumsAreLocalized(t *testing.T) {
	// sproxy:serial: Playwright 浏览器 fixture 共享页面/路由拦截状态，串行更稳。
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	cacheE2EJSONRoute(t, page, "**/api/issues*", e2eIssuesBody)

	cacheE2EOpenConsoleSection(t, page, baseURL, "issues")
	if err := waitLoc(page, "#v2-cs-issues tr:not([data-loading])", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("等待事项表: %v", err)
	}
	text, err := page.Locator("#v2-cs-issues").TextContent()
	if err != nil {
		t.Fatalf("读取事项表: %v", err)
	}
	for _, want := range []string{"文件分块缺失", "需人工处理", "上传失败", "重试中"} {
		if !containsAny(text, []string{want}) {
			t.Fatalf("事项表缺中文标签 %q: %q", want, text)
		}
	}
	for _, raw := range []string{"blob_chunk_missing", "needs_human", "upload_failed", "retrying"} {
		if containsAny(text, []string{raw}) {
			t.Fatalf("事项表不得显示机器值 %q: %q", raw, text)
		}
	}
}
