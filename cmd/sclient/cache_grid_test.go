// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// cache_grid_test.go —— `sclient cache grid` 的渲染纯函数（终端 ASCII 网格）。

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/client"
	"github.com/spf13/cobra"
)

// gridCell 构造测试单元。
func gridCell(index int, offset, length, filled int64, state string) cacheGridCell {
	return cacheGridCell{Index: index, Offset: offset, Length: length, Filled: filled, State: state}
}

// TestGridSymbol_MapsAllStates 锁定状态符号映射（未知回落 '?'，不静默丢弃）。
func TestGridSymbol_MapsAllStates(t *testing.T) {
	t.Parallel()
	cases := map[string]byte{
		"done": '#', "partial": '+', "active": '>', "pending": '.',
		"failed": 'x', "skipped": '/', "weird": '?', "": '?',
	}
	for state, want := range cases {
		if got := gridSymbol(state); got != want {
			t.Fatalf("gridSymbol(%q) = %q, want %q", state, got, want)
		}
	}
}

// TestRenderGridRows_WrapsAndPrefixesOffset 锁定按列折行 + 行首偏移前缀。
func TestRenderGridRows_WrapsAndPrefixesOffset(t *testing.T) {
	t.Parallel()
	const mib = int64(1 << 20)
	cells := []cacheGridCell{
		gridCell(0, 0, 4*mib, 4*mib, "done"),
		gridCell(1, 4*mib, 4*mib, 1*mib, "partial"),
		gridCell(2, 8*mib, 4*mib, 0, "pending"),
		gridCell(3, 12*mib, 4*mib, 0, "failed"),
	}
	rows := renderGridRows(cells, 2)
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2（4 格 / 每行 2 格）", len(rows))
	}
	if !strings.Contains(rows[0], "#+") || !strings.Contains(rows[1], ".x") {
		t.Fatalf("行内容不符: %q", rows)
	}
	if !strings.HasPrefix(strings.TrimSpace(rows[0]), "0 B") || !strings.Contains(rows[1], "8.0 MiB") {
		t.Fatalf("行首偏移不符: %q", rows)
	}
	// 空网格 / 非法列数 ⇒ 无输出（不 panic）。
	if renderGridRows(nil, 8) != nil || renderGridRows(cells, 0) != nil {
		t.Fatal("空网格或非法列数应返回 nil")
	}
}

// TestCacheRangeSummary_MergesAdjacentAndTruncates 锁定区间合并与截断。
func TestCacheRangeSummary_MergesAdjacentAndTruncates(t *testing.T) {
	t.Parallel()
	const mib = int64(1 << 20)
	cells := []cacheGridCell{
		gridCell(0, 0, 4*mib, 4*mib, "done"),
		gridCell(1, 4*mib, 4*mib, 2*mib, "partial"), // 相邻且有填充 ⇒ 合并
		gridCell(2, 8*mib, 4*mib, 0, "pending"),     // 空 ⇒ 断开
		gridCell(3, 12*mib, 4*mib, 4*mib, "done"),
	}
	got := cacheRangeSummary(cells)
	if !strings.Contains(got, "0 B–8.0 MiB") {
		t.Fatalf("相邻区间应合并: %q", got)
	}
	if !strings.Contains(got, "12.0 MiB–16.0 MiB") {
		t.Fatalf("第二段应保留: %q", got)
	}
	// 无填充 ⇒ 空串（不伪造「已缓存」）。
	if cacheRangeSummary([]cacheGridCell{gridCell(0, 0, mib, 0, "pending")}) != "" {
		t.Fatal("无填充时应返回空串")
	}
	// 超过 6 段 ⇒ 截断并给出总段数。
	var many []cacheGridCell
	for i := range 9 {
		many = append(many, gridCell(i, int64(i)*2*mib, mib, mib, "done"))
	}
	if out := cacheRangeSummary(many); !strings.Contains(out, "…共 9 段") {
		t.Fatalf("应截断并标注总段数: %q", out)
	}
}

// TestRenderCacheGrid_FullOutput 锁定整体输出（标题/汇总/图例/网格/未解析）。
func TestRenderCacheGrid_FullOutput(t *testing.T) {
	t.Parallel()
	const mib = int64(1 << 20)
	var resp cacheGridResponse
	resp.LogicalVolume = "baidu"
	resp.Path = "jav/a/b.mp4"
	resp.Size = 8 * mib
	resp.Grid.Basis = 4 * mib
	resp.Grid.Covered = 4 * mib
	resp.Grid.CoverageBP = 5000
	resp.Grid.Cells = []cacheGridCell{
		gridCell(0, 0, 4*mib, 4*mib, "done"),
		gridCell(1, 4*mib, 4*mib, 0, "pending"),
	}
	resp.Unresolved = []cacheUnresolvedItem{{Physical: "s/zz/yy/blob", Reason: "meta_missing"}}

	lines := renderCacheGrid(resp, 8)
	joined := strings.Join(lines, "\n")
	for _, want := range []string{
		"baidu:jav/a/b.mp4", "coverage=50.0%", "covered=4.0 MiB",
		"#=已完成", "已缓存区间：0 B–4.0 MiB", "未解析条目（1）", "s/zz/yy/blob — meta_missing",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("输出缺少 %q:\n%s", want, joined)
		}
	}
	// 网格行必须含两种状态符号。
	if !strings.Contains(joined, "#.") {
		t.Fatalf("网格行不符:\n%s", joined)
	}
}

// TestURLQueryEscape 锁定查询参数转义（中文/空格/斜杠都必须编码）。
func TestURLQueryEscape(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"abc-_.~": "abc-_.~",
		"a b":     "a%20b",
		"a/b":     "a%2Fb",
		"惊":       "%E6%83%8A",
		"a&b=c":   "a%26b%3Dc",
	}
	for in, want := range cases {
		if got := urlQueryEscape(in); got != want {
			t.Fatalf("urlQueryEscape(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestHumanBytes 锁定二进制档格式（与 Web UI pgBytes 同口径）。
func TestHumanBytes(t *testing.T) {
	t.Parallel()
	cases := map[int64]string{
		0: "0 B", -1: "0 B", 512: "512 B",
		1 << 10: "1.0 KiB", 4 << 20: "4.0 MiB", 3 << 30: "3.0 GiB",
	}
	for in, want := range cases {
		if got := humanBytes(in); got != want {
			t.Fatalf("humanBytes(%d) = %q, want %q", in, got, want)
		}
	}
}

// TestWatchCacheGrid_AppendsWhenNotTTY 锁定 --watch 的非 TTY 行为：**追加**输出（带时间戳），
// 不做 ANSI 清屏（重定向到文件时不能刷掉历史）。
func TestWatchCacheGrid_AppendsWhenNotTTY(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"volume":"v","logical_volume":"lv","path":"a.mp4","size":8388608,"basis":4194304,
		 "grid":{"total":8388608,"basis":4194304,"covered":4194304,"coverage_bp":5000,"truncated":false,
		 "cells":[{"index":0,"offset":0,"length":4194304,"filled":4194304,"state":"done"},
		          {"index":1,"offset":4194304,"length":4194304,"filled":0,"state":"pending"}]}}`))
	}))
	defer srv.Close()

	ios, out := newTestIOS()
	svc := client.NewFileClient(srv.URL, client.WithInsecureTLS())
	cmd := &cobra.Command{Use: "grid"}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()
	cmd.SetContext(ctx)

	// interval 1ms + 120ms 超时 ⇒ 至少刷新两轮（验证「循环 + 上下文取消」）。
	if err := watchCacheGrid(cmd, svc, ios, "/api/cache/pools/p/file?volume=v&path=a.mp4", 8, time.Millisecond); err != nil {
		t.Fatalf("watchCacheGrid: %v", err)
	}
	got := out.String()
	if strings.Contains(got, "\x1b[H\x1b[J") {
		t.Fatal("非 TTY 不得输出 ANSI 清屏序列（会刷掉重定向的历史）")
	}
	if n := strings.Count(got, "coverage=50.0%"); n < 2 {
		t.Fatalf("应至少刷新 2 轮，实际 %d 轮:\n%s", n, got)
	}
	if !strings.Contains(got, "[") || !strings.Contains(got, "#.") {
		t.Fatalf("追加输出应带时间戳前缀与网格:\n%s", got)
	}
}

// TestWatchCacheGrid_RetriesOnError 锁定单次失败不终止 watch（网络抖动常见）。
func TestWatchCacheGrid_RetriesOnError(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message":"boom"}`))
			return
		}
		_, _ = w.Write([]byte(`{"logical_volume":"lv","path":"a.mp4","size":4194304,"basis":4194304,
		 "grid":{"total":4194304,"basis":4194304,"covered":0,"coverage_bp":0,"cells":[
		 {"index":0,"offset":0,"length":4194304,"filled":0,"state":"pending"}]}}`))
	}))
	defer srv.Close()

	ios, out := newTestIOS()
	svc := client.NewFileClient(srv.URL, client.WithInsecureTLS())
	cmd := &cobra.Command{Use: "grid"}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	cmd.SetContext(ctx)
	if err := watchCacheGrid(cmd, svc, ios, "/p", 8, time.Millisecond); err != nil {
		t.Fatalf("watchCacheGrid 不应因单次失败返回错误: %v", err)
	}
	if calls.Load() < 2 {
		t.Fatalf("失败后应继续重试，调用次数 = %d", calls.Load())
	}
	if strings.Contains(out.String(), "boom") && !strings.Contains(out.String(), "刷新失败") {
		t.Fatalf("应给出「刷新失败」提示而不是静默:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "pending") && !strings.Contains(out.String(), ".") {
		t.Fatalf("失败后应成功渲染一轮:\n%s", out.String())
	}
}

// TestIsTerminalWriter_BufferIsNotTTY 锁定判定：bytes.Buffer ⇒ false（走追加分支）。
func TestIsTerminalWriter_BufferIsNotTTY(t *testing.T) {
	t.Parallel()
	var b bytes.Buffer
	if isTerminalWriter(&b) {
		t.Fatal("bytes.Buffer 不是终端")
	}
}

// TestMissingRangeSummary_FiltersFragmentsAndCaps 锁定未缓存区间：碎片过滤 + 段数上限 + 长度标注。
func TestMissingRangeSummary_FiltersFragmentsAndCaps(t *testing.T) {
	t.Parallel()
	const mib = int64(1 << 20)
	// 4 格：0 已缓存、1 空（4 MiB）、2 已缓存、3 空（4 MiB）
	cells := []cacheGridCell{
		gridCell(0, 0, 4*mib, 4*mib, "done"),
		gridCell(1, 4*mib, 4*mib, 0, "pending"),
		gridCell(2, 8*mib, 4*mib, 4*mib, "done"),
		gridCell(3, 12*mib, 4*mib, 0, "pending"),
	}
	got, n := missingRangeSummary(cells, 1)
	if n != 2 {
		t.Fatalf("段数 = %d, want 2（两段独立空洞）", n)
	}
	if !strings.Contains(got, "4.0 MiB–8.0 MiB") || !strings.Contains(got, "12.0 MiB–16.0 MiB") {
		t.Fatalf("区间不符: %q", got)
	}
	if !strings.Contains(got, "（4.0 MiB）") {
		t.Fatalf("应标注每段长度: %q", got)
	}
	// 最小长度 8 MiB ⇒ 两段 4 MiB 全被过滤。
	if got, n := missingRangeSummary(cells, 8*mib); n != 0 || got != "" {
		t.Fatalf("minBytes 过滤失败: %q/%d", got, n)
	}
	// 全已缓存 ⇒ 无未缓存区间。
	if got, n := missingRangeSummary([]cacheGridCell{gridCell(0, 0, mib, mib, "done")}, 0); n != 0 || got != "" {
		t.Fatal("全缓存不应报未缓存区间")
	}
	// 超过 8 段 ⇒ 截断并标注总段数。
	many := make([]cacheGridCell, 0, 20)
	for i := range 20 {
		many = append(many, gridCell(i, int64(i)*2*mib, mib, 0, "pending"))
	}
	if out, n := missingRangeSummary(many, 0); n != 20 || !strings.Contains(out, "…共 20 段") {
		t.Fatalf("截断不符: n=%d out=%q", n, out)
	}
}

// TestMergeGridSpans_MergesAdjacentAndOverlaps 锁定区间合并（相邻/重叠都合，升序输入）。
func TestMergeGridSpans_MergesAdjacentAndOverlaps(t *testing.T) {
	t.Parallel()
	cells := []cacheGridCell{
		gridCell(0, 0, 10, 10, "done"),
		gridCell(1, 10, 10, 5, "partial"), // 相邻且有填充 ⇒ 合并（cached 视角）
		gridCell(2, 20, 10, 10, "done"),
	}
	cached := mergeGridSpans(cells, true)
	if len(cached) != 1 || cached[0].start != 0 || cached[0].end != 30 {
		t.Fatalf("已缓存合并 = %+v, want 单段 0–30", cached)
	}
	// 未缓存视角：partial 也算「有未缓存部分」⇒ 只有 [10,20) 是空洞。
	holes := mergeGridSpans(cells, false)
	if len(holes) != 1 || holes[0].start != 10 || holes[0].end != 20 {
		t.Fatalf("未缓存合并 = %+v, want 单段 10–20", holes)
	}
}

// TestRenderCacheGrid_MissingOnly 锁定 --missing-only：隐藏「已缓存区间」摘要并给出空洞统计。
func TestRenderCacheGrid_MissingOnly(t *testing.T) {
	t.Parallel()
	const mib = int64(1 << 20)
	var resp cacheGridResponse
	resp.LogicalVolume = "baidu"
	resp.Path = "a.mp4"
	resp.Size = 8 * mib
	resp.Grid.Basis = 4 * mib
	resp.Grid.Covered = 4 * mib
	resp.Grid.CoverageBP = 5000
	resp.Grid.Cells = []cacheGridCell{
		gridCell(0, 0, 4*mib, 4*mib, "done"),
		gridCell(1, 4*mib, 4*mib, 0, "pending"),
	}
	lines := renderCacheGrid(resp, 8, cacheGridRenderOpts{missingOnly: true, missingMin: 1})
	joined := strings.Join(lines, "\n")
	if strings.Contains(joined, "已缓存区间：") {
		t.Fatalf("--missing-only 不应显示已缓存区间摘要:\n%s", joined)
	}
	if !strings.Contains(joined, "未缓存单元：1 / 2") {
		t.Fatalf("应给出空洞统计:\n%s", joined)
	}
	if !strings.Contains(joined, "未缓存区间（≥1 B，共 1 段）") || !strings.Contains(joined, "4.0 MiB–8.0 MiB") {
		t.Fatalf("应列出未缓存区间:\n%s", joined)
	}
	// 默认（不传 opts）仍显示已缓存区间。
	plain := strings.Join(renderCacheGrid(resp, 8), "\n")
	if !strings.Contains(plain, "已缓存区间：") {
		t.Fatalf("默认应显示已缓存区间:\n%s", plain)
	}
}

// TestWatchCacheGrid_HonorsMissingOnly 锁定 watch 与 --missing-only 共存时**不静默失效**
// （回调路径若漏传 renderOpts，该 flag 在 --watch 下会完全无效）。
func TestWatchCacheGrid_HonorsMissingOnly(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"volume":"v","logical_volume":"lv","path":"a.mp4","size":8388608,"basis":4194304,
		 "grid":{"total":8388608,"basis":4194304,"covered":4194304,"coverage_bp":5000,"truncated":false,
		 "cells":[{"index":0,"offset":0,"length":4194304,"filled":4194304,"state":"done"},
		          {"index":1,"offset":4194304,"length":4194304,"filled":0,"state":"pending"}]}}`))
	}))
	defer srv.Close()

	ios, out := newTestIOS()
	svc := client.NewFileClient(srv.URL, client.WithInsecureTLS())
	cmd := &cobra.Command{Use: "grid"}
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	cmd.SetContext(ctx)
	if err := watchCacheGrid(cmd, svc, ios, "/p", 8, time.Millisecond,
		cacheGridRenderOpts{missingOnly: true, missingMin: 1}); err != nil {
		t.Fatalf("watchCacheGrid: %v", err)
	}
	got := out.String()
	if strings.Contains(got, "已缓存区间：") {
		t.Fatalf("--watch + --missing-only 不应输出已缓存区间摘要:\n%s", got)
	}
	if !strings.Contains(got, "未缓存单元：") {
		t.Fatalf("--watch + --missing-only 应输出空洞统计（flag 不得静默失效）:\n%s", got)
	}
}
