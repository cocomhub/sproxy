// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// issue_detail_test.go 钉住「事项 detail 长度收敛」（2026-12-06）：
// 真机 detail 曾因拼接完整容器路径 + 后端原始错误（含完整远端路径）达到 600–900 字符，
// `sclient issues` 输出被淹没；约定只留可操作事实，详情看日志/trace。

import (
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTruncateIssueDetail(t *testing.T) {
	t.Parallel()
	short := "缺 1 个分块"
	if got := truncateIssueDetail(short); got != short {
		t.Fatalf("短文本不应改动：%q", got)
	}
	// 多字节安全：构造超过上限的中文串，截断后必须是合法 UTF-8 且带省略标记。
	long := strings.Repeat("分块缺失", issueDetailMaxRunes)
	got := truncateIssueDetail(long)
	if utf8.RuneCountInString(got) > issueDetailMaxRunes+len("…（详情见服务端日志 / sclient volume trace）") {
		t.Fatalf("截断后仍过长（%d runes）", utf8.RuneCountInString(got))
	}
	if !utf8.ValidString(got) {
		t.Fatal("截断必须按 rune 边界（不得切半字符）")
	}
	if !strings.HasSuffix(got, "）") || !strings.Contains(got, "详情见服务端日志") {
		t.Fatalf("截断后应带提示：%q", got[len(got)-30:])
	}
}

// TestReportChunkMissingOnRead_DetailShort 读失败事项不再拼接容器与后端原始错误。
func TestReportChunkMissingOnRead_DetailShort(t *testing.T) {
	t.Parallel()
	rep := &recordingReporter{}
	s := &SecretdataFS{opts: Options{Algorithm: testAlgo, VolumeName: "v1", IssueReporter: rep}}
	// 构造一个「not found」错误（必须 errors.Is(os.ErrNotExist)）并带完整远端路径。
	err := &notFoundWithPath{p: "/来自：本地电脑/sp/s/" + strings.Repeat("A", 200) + "/blob"}
	s.reportChunkMissingOnRead("a/x.bin", "c1/"+strings.Repeat("B", 100), 8, err)
	got := rep.snapshot()
	if len(got) != 1 {
		t.Fatalf("应登记 1 条：%+v", got)
	}
	d := got[0].detail
	if strings.Contains(d, "来自：本地电脑") || strings.Contains(d, strings.Repeat("B", 20)) {
		t.Fatalf("detail 不得拼接容器/远端路径（应在日志）：%q", d)
	}
	if !strings.Contains(d, "chunk=8") || !strings.Contains(d, "repair-chunks") {
		t.Fatalf("detail 必须保留可操作事实：%q", d)
	}
	if utf8.RuneCountInString(d) > issueDetailMaxRunes {
		t.Fatalf("detail 超出上限（%d runes）", utf8.RuneCountInString(d))
	}
}

// notFoundWithPath 是 errors.Is(os.ErrNotExist) 的错误（模拟 baidupcs not found，带长路径）。
type notFoundWithPath struct{ p string }

func (e *notFoundWithPath) Error() string { return "baidupcs: not found: " + e.p }
func (e *notFoundWithPath) Is(target error) bool {
	return target == os.ErrNotExist
}
