// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// cache_grid_test.go —— `sclient cache grid` 的渲染纯函数（终端 ASCII 网格）。

import (
	"strings"
	"testing"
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
