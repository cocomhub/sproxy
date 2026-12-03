// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestWriteCachePurgeResult_ScopeAndWarnings 锁定结果文案：范围、残留告警、force 提示。
func TestWriteCachePurgeResult_ScopeAndWarnings(t *testing.T) {
	t.Parallel()
	ios, out, errOut := newCacheTestStreams()
	writeCachePurgeResult(ios, "baidu",
		cachePurgeReq{Volume: "baidu", Path: "jav/a"},
		cachePurgeResp{Success: true, Removed: 3, Bytes: 8 << 20, Warning: "entries_detached_residual_files"})
	got := out.String()
	if !strings.Contains(got, "已清空 baidu 的本地缓存（前缀 jav/a）") {
		t.Fatalf("应展示范围: %s", got)
	}
	if !strings.Contains(got, "3 条 · 8.0 MiB") {
		t.Fatalf("应展示条数与字节: %s", got)
	}
	if !strings.Contains(errOut.String(), "部分缓存文件未能物理删除") {
		t.Fatalf("有残留告警时必须显式提示: %s", errOut.String())
	}
	if strings.Contains(errOut.String(), "--force") {
		t.Fatalf("未 force 时不应提示丢弃副本: %s", errOut.String())
	}

	// 整卷 + force：范围写「整卷」，并提示不可恢复。
	ios2, out2, errOut2 := newCacheTestStreams()
	writeCachePurgeResult(ios2, "baidu", cachePurgeReq{Volume: "baidu", Force: true},
		cachePurgeResp{Success: true, Removed: 1, Bytes: 10})
	if !strings.Contains(out2.String(), "整卷") {
		t.Fatalf("空 path 应展示「整卷」: %s", out2.String())
	}
	if !strings.Contains(errOut2.String(), "已按 --force 丢弃 awaiting_upload 副本（不可恢复）") {
		t.Fatalf("force 时必须提示不可恢复: %s", errOut2.String())
	}
}

// TestTrimSlash 锁定前缀归一（空串=整卷，与服务端匹配口径一致）。
func TestTrimSlash(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"/jav/a/": "jav/a", "jav/a": "jav/a", "": "", "/": "", "//x//": "x",
	}
	for in, want := range cases {
		if got := trimSlash(in); got != want {
			t.Fatalf("trimSlash(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestCmdCachePurge_RequiresYes 锁定：不给 --yes 时不发请求（避免误删本地副本）。
func TestCmdCachePurge_RequiresYes(t *testing.T) {
	t.Parallel()
	ios, _, errOut := newCacheTestStreams()
	cmd := newCmdCachePurge(fakeFactory{}, ios)
	cmd.SetArgs([]string{"baidu"})
	cmd.SetOut(ios.Out)
	cmd.SetErr(ios.ErrOut)
	if err := cmd.Execute(); err == nil {
		t.Fatal("未给 --yes 应返回错误（不得静默执行）")
	}
	if !strings.Contains(errOut.String(), "确认请加 --yes") {
		t.Fatalf("应提示需要 --yes: %s", errOut.String())
	}
}

// TestCmdCachePurge_TrimsPrefixAndPosts 锁定：前缀归一后随请求发出（空=整卷）。
func TestCmdCachePurge_TrimsPrefixAndPosts(t *testing.T) {
	t.Parallel()
	var gotBody string
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		buf, _ := io.ReadAll(r.Body)
		gotBody = string(buf)
		_, _ = w.Write([]byte(`{"success":true,"removed":2,"bytes":1024}`))
	}))
	defer srv.Close()

	ios, out, _ := newCacheTestStreams()
	cmd := newCmdCachePurge(fakeFactory{base: srv.URL}, ios)
	cmd.SetArgs([]string{"baidu", "--path", "/jav/a/", "--yes"})
	cmd.SetOut(ios.Out)
	cmd.SetErr(ios.ErrOut)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if gotPath != "/api/cache/purge" {
		t.Fatalf("请求路径 = %q", gotPath)
	}
	if !strings.Contains(gotBody, `"volume":"baidu"`) || !strings.Contains(gotBody, `"path":"jav/a"`) {
		t.Fatalf("请求体应带归一后的前缀: %s", gotBody)
	}
	if strings.Contains(gotBody, `"force":true`) {
		t.Fatalf("未加 --force 不应置 force: %s", gotBody)
	}
	if !strings.Contains(out.String(), "2 条") {
		t.Fatalf("应展示条数: %s", out.String())
	}
}
