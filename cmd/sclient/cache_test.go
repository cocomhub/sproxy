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
	"github.com/spf13/cobra"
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
	// UnresolvedReasons 与服务端响应同构（原因分布）。
	UnresolvedReasons map[string]int `json:"unresolved_reasons,omitempty"`
	SizeLowerBound    bool           `json:"size_lower_bound,omitempty"`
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

// TestWriteCacheFiles_EmptyPageVsEmptyPool 锁定「本页为空」≠「池为空」的措辞。
//
// 真实缺陷（2026-12-04 生产实测）：`cache files <pool> --offset 9999` 对一个有 2 条记录的池
// 输出「池 X：没有缓存条目（total=2）」—— 前半句断言池是空的，与 total=2 自相矛盾，
// 运维会误判「缓存被清空了」。必须区分「池为空」与「本页无数据」并给出可操作提示。
func TestWriteCacheFiles_EmptyPageVsEmptyPool(t *testing.T) {
	t.Parallel()
	ios, out, _ := newCacheTestStreams()
	writeCacheFiles(ios, cacheFilesResponse{Pool: "p", Total: 2})
	got := out.String()
	if strings.Contains(got, "没有缓存条目") {
		t.Fatalf("池非空时不得说「没有缓存条目」: %s", got)
	}
	if !strings.Contains(got, "total=2") || !strings.Contains(got, "offset") {
		t.Fatalf("应说明总数与 offset 越界: %s", got)
	}
}

// TestWriteCacheFiles_MarksSizeLowerBound 锁定「文件大小只是下界」的显式标注：
// 无解析器卷上若只有满窗部分条目，服务端推不出真实文件长度（只能证明「至少到窗口末端」）
// ⇒ `size`/`coverage_bp` 都是下界。CLI 必须把这一点显示出来，否则运维会把「≥50%」
// 误读成「精确 50%」，据此判断缓存是否完整。
func TestWriteCacheFiles_MarksSizeLowerBound(t *testing.T) {
	t.Parallel()
	ios, out, _ := newCacheTestStreams()
	resp := cacheFilesResponse{Pool: "p", Total: 1}
	resp.Files = append(resp.Files, cacheTestFile{
		Volume: "ext", LogicalVolume: "ext", Path: "alice/user/big.bin",
		Size: 8 << 20, CachedBytes: 4 << 20, CoverageBP: 5000, Entries: 1,
		SizeLowerBound: true,
	})
	writeCacheFiles(ios, resp)
	stdout := out.String()
	// 大小与覆盖率都带「≥」前缀（既不是精确值，就不能按精确值展示）。
	if !strings.Contains(stdout, "≥") {
		t.Fatalf("下界行必须带 ≥ 标注：%s", stdout)
	}
	if !strings.Contains(stdout, "≥8.0 MiB") && !strings.Contains(stdout, "≥8388608 B") {
		t.Fatalf("文件大小应标为下界：%s", stdout)
	}
	// 精确行不得出现 ≥（避免把精确值也标成下界，噪音化标注）。
	ios2, out2, _ := newCacheTestStreams()
	resp2 := cacheFilesResponse{Pool: "p", Total: 1}
	resp2.Files = append(resp2.Files, cacheTestFile{
		Volume: "ext", Path: "alice/user/exact.bin", Size: 100, CachedBytes: 100, CoverageBP: 10000, Entries: 1,
	})
	writeCacheFiles(ios2, resp2)
	if strings.Contains(out2.String(), "≥") {
		t.Fatalf("精确行不得出现 ≥ 标注：%s", out2.String())
	}
}

// TestBuildCacheQuery 锁定 CLI 查询串构造：`--sort` 进入请求、空值不追加、前缀/卷照旧。
//
// 真实接线缺口（2026-12-03）：服务端与 Web UI 都支持 `sort`，但 CLI 两个缓存子命令**都没暴露
// `--sort`** ⇒ 运维在命令行（本仓常态，UI 需要浏览器）排查「哪些条目最久未访问 / 该淘汰」时
// 用不上这个能力。
func TestBuildCacheQuery(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		pairs [][2]string
		want  string
	}{
		{"仅分页", [][2]string{{"limit", "50"}, {"offset", "0"}}, "limit=50&offset=0"},
		{"全过滤", [][2]string{{"volume", "mydisk"}, {"prefix", "s/ab"}, {"sort", "access"},
			{"limit", "10"}, {"offset", "20"}}, "volume=mydisk&prefix=s%2Fab&sort=access&limit=10&offset=20"},
		{"空 sort 不追加", [][2]string{{"sort", ""}, {"limit", "5"}, {"offset", "0"}}, "limit=5&offset=0"},
		{"需要转义的值", [][2]string{{"prefix", "a b&c"}, {"limit", "1"}, {"offset", "0"}},
			"prefix=a+b%26c&limit=1&offset=0"},
	}
	for _, tc := range cases {
		if got := buildCacheQuery(tc.pairs...); got != tc.want {
			t.Errorf("%s: buildCacheQuery = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestCacheSubcommandsExposeSort 锁定 CLI 两个缓存子命令都注册了 `--sort`
// （服务端与 UI 都有该参数，CLI 漏掉 = 运维在命令行用不上）。
func TestCacheSubcommandsExposeSort(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"files", "entries"} {
		var cmd *cobra.Command
		for _, c := range NewCmdCache(nil, cli.IOStreams{}).Commands() {
			if c.Name() == name {
				cmd = c
			}
		}
		if cmd == nil {
			t.Fatalf("找不到子命令 %s", name)
		}
		f := cmd.Flags().Lookup("sort")
		if f == nil {
			t.Fatalf("%s 未注册 --sort（服务端/UI 已支持，CLI 漏接）", name)
		}
		// usage 必须写明可选值，否则运维只能猜。
		if !strings.Contains(f.Usage, "coverage") && !strings.Contains(f.Usage, "access") {
			t.Fatalf("%s --sort 的 usage 未列出可选值：%q", name, f.Usage)
		}
	}
}

// TestFormatUnresolvedReasons_AndHint 锁定未解析原因的渲染与可操作建议。
//
// 生产实测（2026-12-04）：145 条目里 43 条未解析，CLI 只说「有 43 条无法解析（原因见 /file 端点）」
// —— 用户不知道是「文件已删」还是「卷有问题」，也不知道下一步做什么。
func TestFormatUnresolvedReasons_AndHint(t *testing.T) {
	t.Parallel()
	got := formatUnresolvedReasons(map[string]int{"not_found": 40, "meta_missing": 3})
	if got != "meta_missing=3 not_found=40" {
		t.Fatalf("原因渲染 = %q（需按名排序、确定性）", got)
	}
	if formatUnresolvedReasons(nil) != "未知" {
		t.Fatalf("空分布应显式说明未知")
	}
	// 建议按「更能指导排查」的优先级：候选超限 > meta 缺失 > 歧义 > 未找到。
	if h := unresolvedReasonHint(map[string]int{"too_many_candidates": 1, "not_found": 9}); !strings.Contains(h, "--prefix") {
		t.Fatalf("候选超限应建议缩小前缀：%s", h)
	}
	if h := unresolvedReasonHint(map[string]int{"meta_missing": 1}); !strings.Contains(h, "容器 meta") {
		t.Fatalf("meta 缺失应指向卷读取：%s", h)
	}
	if h := unresolvedReasonHint(map[string]int{"ambiguous": 1}); !strings.Contains(h, "人工确认") {
		t.Fatalf("歧义应要求人工确认：%s", h)
	}
	if h := unresolvedReasonHint(map[string]int{"not_found": 43}); !strings.Contains(h, "cache purge") {
		t.Fatalf("未找到应给出清理命令：%s", h)
	}
	if unresolvedReasonHint(map[string]int{"weird": 1}) != "" {
		t.Fatal("未知原因不应编造建议")
	}
}
