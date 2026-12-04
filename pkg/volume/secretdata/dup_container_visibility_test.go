// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// dup_container_visibility_test.go 锁定「重复容器必须可见且可定位」（2026-12-04 部署实测）。
//
// 真实数据：某部署实例每次启动打 **363 条** WARN（363 个逻辑目录各多出 1 个容器），
// 此前只有逐条日志：
//   - 运维无法在 `/api/issues` 看到「哪些目录有影子容器」（其中可能有未挂载的数据）；
//   - 每启动一次 363 条 WARN，把其它告警淹没。
// ⇒ 收敛为：①每组登记一条事项（needs_human，含 keep/ignored 名与 mtime）；②每组只打**一条**
// Debug；③装配末尾打**一条**汇总（组数/容器数）。

import (
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
)

// TestRegisterCanonicalContainers_ReportsOneIssuePerGroup 每组必须登记一条事项。
func TestRegisterCanonicalContainers_ReportsOneIssuePerGroup(t *testing.T) {
	t.Parallel()
	rep := &recordingReporter{}
	s := &SecretdataFS{opts: Options{VolumeName: "vol1", Algorithm: testAlgo, IssueReporter: rep},
		dirSegs: map[string]string{}, dirIDs: map[string]string{}, dirMTime: map[string]int64{},
		dirs: map[string]struct{}{}, dirParents: map[string]string{}}

	dm := func(id string, mtime string) *dirMeta {
		return &dirMeta{Version: 1, Type: "dir", DirID: id, Name: "x", MTime: mtime}
	}
	// 两个逻辑目录各有两个容器（其中一个落选）。
	scans := []dirScan{
		{container: "AAAka", dm: dm("id1", "2026-12-01T00:00:00Z")},
		{container: "BBBkb", dm: dm("id1", "2026-12-02T00:00:00Z")},
		{container: "CCCkc", dm: dm("id2", "2026-12-01T00:00:00Z")},
		{container: "DDDkd", dm: dm("id2", "2026-12-03T00:00:00Z")},
	}
	byRel := map[string][]int{"dirA": {0, 1}, "dirB": {2, 3}}
	res := make([]dirRes, len(scans))

	if groups, containers := s.registerCanonicalContainers(scans, byRel, res); groups != 2 || containers != 2 {
		t.Fatalf("计数应为 2 组 / 2 个落选容器，实际 %d/%d", groups, containers)
	}
	got := rep.snapshot()
	if len(got) != 2 {
		t.Fatalf("每组必须登记 1 条事项（共 2 组）：%+v", got)
	}
	for _, it := range got {
		if it.kind != "dir_container_duplicate" {
			t.Fatalf("kind 不符：%+v", it)
		}
		if it.volume != "vol1" {
			t.Fatalf("必须带卷名：%+v", it)
		}
		if it.path != "dirA" && it.path != "dirB" {
			t.Fatalf("path 必须是逻辑目录 rel（可定位）：%+v", it)
		}
		if it.retryable {
			t.Fatalf("重复容器需人工核对（可能含未挂载数据），不可自动重试：%+v", it)
		}
		if !strings.Contains(it.detail, "容器") {
			t.Fatalf("detail 必须说明处置方式：%+v", it)
		}
	}
}

// TestDupSummaryText 汇总文案必须给出组数与容器数（替代逐条 363 条 WARN）。
func TestDupSummaryText(t *testing.T) {
	t.Parallel()
	txt := dupContainersSummary(363, 363)
	if !strings.Contains(txt, "363") {
		t.Fatalf("汇总必须含数量：%q", txt)
	}
	if !strings.Contains(txt, "事项") {
		t.Fatalf("汇总必须提示已登记事项（可定位）：%q", txt)
	}
	if dupContainersSummary(0, 0) != "" {
		t.Fatalf("无重复时不得输出汇总：%q", dupContainersSummary(0, 0))
	}
}

// TestIsMetaBlobPathUnaffectedGuard 确保本文件不会误改 classify（占位防回归）。
func TestIsMetaBlobPathUnaffectedGuard(t *testing.T) {
	t.Parallel()
	if !isMetaBlobPath("ctr/" + mustName(t, true)) {
		t.Fatal("meta blob 必须判为 meta")
	}
	if isMetaBlobPath("ctr/" + mustName(t, false)) {
		t.Fatal("数据 blob 不得判为 meta")
	}
}

// mustName 构造 meta/数据 blob 名（测试夹具）。
func mustName(t *testing.T, meta bool) string {
	t.Helper()
	if meta {
		n, err := shardseal.MetaNameConv([]byte(strings.Repeat("m", 32)), "group0000")
		if err != nil {
			t.Fatalf("MetaNameConv: %v", err)
		}
		return n
	}
	n, err := shardseal.ChunkNameConv([]byte(strings.Repeat("c", 32)), "group0000")
	if err != nil {
		t.Fatalf("ChunkNameConv: %v", err)
	}
	return n
}

// TestRegisterCanonicalContainers_SummaryCountsOnlyDupGroups 汇总的组数必须只统计**真有落选**的组。
//
// 真机抓到（2026-12-04）：无条件 `dupGroups++` 让汇总报出 `1091 个目录 / 363 个落选容器`，
// 而实际是 363 组 × 1 个落选 ⇒ 数字自相矛盾，会把排查引向错误方向。
func TestRegisterCanonicalContainers_SummaryCountsOnlyDupGroups(t *testing.T) {
	t.Parallel()
	rep := &recordingReporter{}
	s := &SecretdataFS{opts: Options{VolumeName: "vol1", Algorithm: testAlgo, IssueReporter: rep},
		dirSegs: map[string]string{}, dirIDs: map[string]string{}, dirMTime: map[string]int64{},
		dirs: map[string]struct{}{}, dirParents: map[string]string{}}
	dm := func(id string) *dirMeta {
		return &dirMeta{Version: 1, Type: "dir", DirID: id, Name: "x", MTime: "2026-12-01T00:00:00Z"}
	}
	// 组 A 有两个容器（1 个落选）；组 B、C 各一个（无重复）。
	scans := []dirScan{{container: "Aa", dm: dm("id1")}, {container: "Ab", dm: dm("id1")},
		{container: "Bc", dm: dm("id2")}, {container: "Cd", dm: dm("id3")}}
	byRel := map[string][]int{"dirA": {0, 1}, "dirB": {2}, "dirC": {3}}
	res := make([]dirRes, len(scans))

	groups, containers := s.registerCanonicalContainers(scans, byRel, res)
	// 3 个逻辑目录里只有 1 组真有落选容器 ⇒ 汇总必须报 1/1（不是 3/1）。
	if groups != 1 || containers != 1 {
		t.Fatalf("汇总计数应只统计真有落选的组：groups=%d containers=%d（逻辑目录总数=3）", groups, containers)
	}
	if got := rep.snapshot(); len(got) != 1 {
		t.Fatalf("只有 1 组真有落选容器 ⇒ 应登记 1 条：%+v", got)
	}
	if txt := dupContainersSummary(groups, containers); txt == "" {
		t.Fatal("有重复时汇总不得为空")
	}
}
