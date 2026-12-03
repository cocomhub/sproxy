// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestRenderCacheEntries_SortStatesAndWarnings 锁定条目列表渲染：排序、状态统计、awaiting_upload 警示。
func TestRenderCacheEntries_SortStatesAndWarnings(t *testing.T) {
	t.Parallel()
	resp := cacheEntriesResp{
		Pool: "p", Total: 3, Offset: 0, Limit: 50,
		Entries: []cacheEntryItem{
			{Volume: "mydisk", Path: "s/zz/b", Size: 1024, State: "awaiting_upload", Storage: 0, WindowPart: true},
			{Volume: "mydisk", Path: "s/aa/a", Size: 2048, State: "clean", Storage: 1},
			{Volume: "other", Path: "x/c", Size: 512, State: "clean", Storage: 0},
		},
	}
	lines := renderCacheEntries(resp)
	joined := strings.Join(lines, "\n")
	if !strings.Contains(lines[0], "total=3") {
		t.Fatalf("抬头应含 total: %q", lines[0])
	}
	// 排序：mydisk 的 s/aa 在 s/zz 前，other 最后（用有序切片断言，避免复合否定条件）。
	idx := func(sub string) int { return strings.Index(joined, sub) }
	ordered := []int{idx("s/aa/a"), idx("s/zz/b"), idx("x/c")}
	if ordered[0] < 0 || ordered[0] > ordered[1] || ordered[1] > ordered[2] {
		t.Fatalf("应按 卷/路径 排序:\n%s", joined)
	}
	if !strings.Contains(joined, "窗口") {
		t.Fatalf("窗口条目应标注:\n%s", joined)
	}
	if !strings.Contains(joined, "本页合计：3 条 · 3.5 KiB") {
		t.Fatalf("应汇总条数与字节:\n%s", joined)
	}
	if !strings.Contains(joined, "awaiting_upload=1 clean=2") {
		t.Fatalf("应汇总状态计数:\n%s", joined)
	}
	if !strings.Contains(joined, "1 条 awaiting_upload（尚未补传远端的唯一副本，不可淘汰）") {
		t.Fatalf("有 awaiting_upload 时必须警示:\n%s", joined)
	}
}

// TestRenderCacheEntries_Empty 锁定空结果（不伪造条目）。
func TestRenderCacheEntries_Empty(t *testing.T) {
	t.Parallel()
	lines := renderCacheEntries(cacheEntriesResp{Pool: "p", Total: 0})
	if !strings.Contains(strings.Join(lines, "\n"), "没有匹配的缓存条目") {
		t.Fatalf("空结果应显式说明: %v", lines)
	}
}

// TestCmdCacheEntries_RequestShape 锁定请求形状：过滤参数（含前缀归一）与分页都进 query。
func TestCmdCacheEntries_RequestShape(t *testing.T) {
	t.Parallel()
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		_, _ = w.Write([]byte(`{"pool":"p","total":1,"offset":0,"limit":25,"entries":[
		 {"volume":"mydisk","path":"s/aa/a","size":10,"state":"clean","storage":0}]}`))
	}))
	defer srv.Close()

	ios, out, _ := newCacheTestStreams()
	cmd := newCmdCacheEntries(fakeFactory{base: srv.URL}, ios)
	cmd.SetArgs([]string{"p", "--volume", "mydisk", "--state", "awaiting_upload", "--prefix", "/s/aa/", "--limit", "25"})
	cmd.SetOut(ios.Out)
	cmd.SetErr(ios.ErrOut)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	for _, want := range []string{"limit=25", "volume=mydisk", "state=awaiting_upload", "prefix=s%2Faa"} {
		if !strings.Contains(gotQuery, want) {
			t.Fatalf("query 缺少 %q：%s", want, gotQuery)
		}
	}
	if !strings.Contains(out.String(), "s/aa/a") {
		t.Fatalf("应渲染条目:\n%s", out.String())
	}
}

// TestRenderCacheEntries_WindowRange 锁定窗口条目带区间（同一 blob 多窗口必须可区分）。
func TestRenderCacheEntries_WindowRange(t *testing.T) {
	t.Parallel()
	w, off, end := 3, int64(12<<20), int64(16<<20)
	lines := renderCacheEntries(cacheEntriesResp{
		Pool: "p", Total: 2,
		Entries: []cacheEntryItem{
			{Volume: "v", Path: "blob-a", Size: 4 << 20, State: "clean", WindowPart: true, Window: &w, PartOff: &off, PartEnd: &end},
			{Volume: "v", Path: "blob-b", Size: 4 << 20, State: "clean", WindowPart: true},
		},
	})
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "窗口 w3 [12.0 MiB,16.0 MiB)") {
		t.Fatalf("窗口条目应带区间: %s", joined)
	}
	if !strings.Contains(joined, "窗口 （区间未知）") {
		t.Fatalf("缺字段时应显式标注 unknown 而不是留空: %s", joined)
	}
}

// TestCmdCacheEntries_WindowRangeDecoded 锁定 JSON 解码（*int / *int64 字段不被静默丢弃）。
func TestCmdCacheEntries_WindowRangeDecoded(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"pool":"p","total":1,"entries":[
		 {"volume":"v","path":"blob","size":4194304,"state":"clean","window_part":true,
		  "window":5,"part_off":20971520,"part_end":25165824}]}`))
	}))
	defer srv.Close()
	ios, out, _ := newCacheTestStreams()
	cmd := newCmdCacheEntries(fakeFactory{base: srv.URL}, ios)
	cmd.SetArgs([]string{"p"})
	cmd.SetOut(ios.Out)
	cmd.SetErr(ios.ErrOut)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !strings.Contains(out.String(), "w5 [20.0 MiB,24.0 MiB)") {
		t.Fatalf("应渲染解码后的窗口区间:\n%s", out.String())
	}
}
