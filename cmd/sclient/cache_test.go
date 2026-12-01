// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// cache_test.go —— `sclient cache files` 的输出与「解析器是否生效」判定（纯函数级）。
//
// 回归背景（2026-12-01）：缓存「按原始文件聚合」是否生效，只能靠 UI 或手写签名 curl 核对。
// 本命令提供一条可脚本化的判据：聚合行数（logical_volume != volume）+ 未解析计数。

import (
	"bytes"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cli"
)

// cacheTestFile 是 cacheFilesResponse.Files 的元素类型别名（避免测试里重复匿名结构体）。
type cacheTestFile = struct {
	Volume        string `json:"volume"`
	LogicalVolume string `json:"logical_volume"`
	Path          string `json:"path"`
	Size          int64  `json:"size"`
	CachedBytes   int64  `json:"cached_bytes"`
	CoverageBP    int    `json:"coverage_bp"`
	Entries       int    `json:"entries"`
	Unresolved    int    `json:"unresolved"`
}

// newCacheTestStreams 返回缓冲输出流。
func newCacheTestStreams() (cli.IOStreams, *bytes.Buffer, *bytes.Buffer) {
	var out, errOut bytes.Buffer
	return cli.IOStreams{Out: &out, ErrOut: &errOut}, &out, &errOut
}

// TestWriteCacheFiles_ReportsAggregation 锁定「已聚合」判定与逐行格式。
func TestWriteCacheFiles_ReportsAggregation(t *testing.T) {
	t.Parallel()
	ios, out, errOut := newCacheTestStreams()
	var resp cacheFilesResponse
	resp.Pool = "mydisk-cipher"
	resp.Total = 2
	resp.Files = append(resp.Files, cacheTestFile{Volume: "mydisk", LogicalVolume: "baidu", Path: "jav/a/b.mp4", Size: 100, CachedBytes: 50, CoverageBP: 5000, Entries: 2})
	resp.Files = append(resp.Files, cacheTestFile{Volume: "mydisk", LogicalVolume: "mydisk", Path: "s/zz/blob", Size: 10, CachedBytes: 10, CoverageBP: 10000, Entries: 1, Unresolved: 1})

	writeCacheFiles(ios, resp)

	stdout := out.String()
	if !strings.Contains(stdout, "baidu:jav/a/b.mp4") || !strings.Contains(stdout, "50.0%") {
		t.Fatalf("应展示语义路径与覆盖率: %s", stdout)
	}
	if !strings.Contains(stdout, "已聚合到原始文件：1 / 2 行") {
		t.Fatalf("应给出聚合行数判定: %s", stdout)
	}
	if !strings.Contains(errOut.String(), "1 条物理条目无法解析") {
		t.Fatalf("应提示未解析条目: %s", errOut.String())
	}
	// 有聚合行 ⇒ 不得出现「解析器可能未装配」告警。
	if strings.Contains(errOut.String(), "可能未装配") {
		t.Fatalf("已聚合时不应告警未装配: %s", errOut.String())
	}
}

// TestWriteCacheFiles_WarnsWhenNotAggregated 锁定「未聚合」告警（此前只能靠界面猜）。
func TestWriteCacheFiles_WarnsWhenNotAggregated(t *testing.T) {
	t.Parallel()
	ios, _, errOut := newCacheTestStreams()
	resp := cacheFilesResponse{Pool: "p", Total: 1}
	resp.Files = append(resp.Files, cacheTestFile{Volume: "mydisk", LogicalVolume: "mydisk", Path: "s/ab/blob", Size: 4, CachedBytes: 4, CoverageBP: 10000, Entries: 1})
	writeCacheFiles(ios, resp)
	if !strings.Contains(errOut.String(), "密文 blob 解析器可能未装配") {
		t.Fatalf("未聚合时必须告警: %s", errOut.String())
	}
}

// TestWriteCacheFiles_EmptyPool 锁定空池输出（不伪造数据）。
func TestWriteCacheFiles_EmptyPool(t *testing.T) {
	t.Parallel()
	ios, out, _ := newCacheTestStreams()
	writeCacheFiles(ios, cacheFilesResponse{Pool: "p", Total: 0})
	if !strings.Contains(out.String(), "没有缓存条目") {
		t.Fatalf("空池应显式说明: %s", out.String())
	}
}
