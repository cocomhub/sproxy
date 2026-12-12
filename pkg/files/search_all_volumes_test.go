// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// search_all_volumes_test.go 钉住「全卷搜索」（设计 2026-10-30 D4 定案）：
// 本地卷走内存索引、外部卷经 `VolumeViewLister`（装配层视图 = 卷状态缓存）递归列举，
// 结果聚合；深度/条目预算受限；单卷失败隔离；tag 过滤只作用于本地卷。

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	testutil "github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// searchEnv 构造「本地默认卷 + 外部卷 v-ext」的搜索环境（viewList 提供外部卷列举）。
func searchEnv(t *testing.T) (*dirsEnv, *viewListSet, *fakeExternalVolume) {
	t.Helper()
	env := viewEnv(t, false) // 多卷 + vls
	ext := &fakeExternalVolume{tree: map[string][]ExternalEntry{}}
	env.enableExternalVolume(t, volume.Volume{Name: "v-ext", Type: "fakeext"}, ext)
	vls, ok := env.viewList.(*viewListSet)
	if !ok {
		t.Fatal("env.viewList 未设置为 *viewListSet")
	}
	// 远端卷递归搜索**默认开启**（功能完整性）；本文件用例验证聚合语义，无需额外开关。
	env.rebuild()
	return env, vls, ext
}

// TestSearch_AggregatesLocalAndExternalVolumes：本地索引结果 + 外部卷递归结果聚合，
// 外部文件带 Volume，目录条目跨卷只出现一次。
//
// 变异：去掉 Search 的外部卷分支 ⇒ 外部命中缺失 ⇒ 红。
func TestSearch_AggregatesLocalAndExternalVolumes(t *testing.T) {
	t.Parallel()
	env, _, ext := searchEnv(t)
	userAbs, ok := env.tenantFor("alice").Root().Abs("user")
	if !ok {
		t.Fatal("Abs(user) 失败")
	}
	if err := os.MkdirAll(userAbs, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(userAbs, "keep-local.txt"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	ext.tree[""] = []ExternalEntry{
		{Name: "ext-a.txt", Size: 7, MTime: 11},
		{Name: "extdir", IsDir: true},
	}
	ext.tree["extdir"] = []ExternalEntry{{Name: "ext-b.txt", Size: 9}}

	// 本地：索引命中。
	res, err := env.svc.Search(t.Context(), SearchQuery{Owner: "alice", Query: "keep-local"})
	if err != nil || len(res.Files) != 1 {
		t.Fatalf("本地搜索: n=%d err=%v", len(res.Files), err)
	}
	if res.Files[0].Volume != "default" {
		t.Fatalf("本地命中 Volume=%q, want default", res.Files[0].Volume)
	}
	// 外部：顶层 + 子目录递归命中，带卷名。
	res, err = env.svc.Search(t.Context(), SearchQuery{Owner: "alice", Query: "ext-"})
	if err != nil {
		t.Fatalf("外部搜索: %v", err)
	}
	if len(res.Files) != 2 {
		t.Fatalf("外部卷递归命中 = %d, want 2: %+v", len(res.Files), res.Files)
	}
	names := map[string]string{}
	for _, f := range res.Files {
		names[f.Name] = f.Volume
	}
	if names["ext-a.txt"] != "v-ext" || names["extdir/ext-b.txt"] != "v-ext" {
		t.Fatalf("外部命中路径/卷名错误: %+v", names)
	}
	// 目录条目：IsDir、Volume 空。
	res, err = env.svc.Search(t.Context(), SearchQuery{Owner: "alice", Query: "extdir"})
	if err != nil || len(res.Files) != 1 {
		t.Fatalf("目录搜索: n=%d err=%v", len(res.Files), err)
	}
	if !res.Files[0].IsDir || res.Files[0].Name != "extdir" || res.Files[0].Volume != "" {
		t.Fatalf("目录条目应 {IsDir:true, Name:extdir, Volume:\"\"}, got %+v", res.Files[0])
	}
}

// TestSearch_ExternalFailureIsolated：外部卷列举失败不影响本地结果，搜索本身不报错。
func TestSearch_ExternalFailureIsolated(t *testing.T) {
	t.Parallel()
	env, _, ext := searchEnv(t)
	userAbs, ok := env.tenantFor("alice").Root().Abs("user")
	if !ok {
		t.Fatal("Abs(user) 失败")
	}
	if err := os.MkdirAll(userAbs, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(userAbs, "keep.txt"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	ext.listErr = errors.New("remote boom")
	res, err := env.svc.Search(t.Context(), SearchQuery{Owner: "alice", Query: "keep"})
	if err != nil {
		t.Fatalf("外部卷失败不应使搜索报错: %v", err)
	}
	if len(res.Files) != 1 || res.Files[0].Name != "keep.txt" {
		t.Fatalf("本地结果应保留, got %+v", res.Files)
	}
}

// TestSearch_ExternalDepthBounded：自嵌套目录不得无限递归（深度上限生效）。
//
// 变异：去掉 depth 上限 ⇒ 递归不终止（测试超时/栈溢出）。
func TestSearch_ExternalDepthBounded(t *testing.T) {
	t.Parallel()
	env, vls, ext := searchEnv(t)
	ext.tree[""] = []ExternalEntry{{Name: "loop", IsDir: true}}
	ext.tree["loop"] = []ExternalEntry{{Name: "loop", IsDir: true}}

	res, err := env.svc.Search(t.Context(), SearchQuery{Owner: "alice", Query: "loop"})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(res.Files) > searchExternalMaxDepth+2 {
		t.Fatalf("递归深度未受限：命中 %d 条（max depth %d）", len(res.Files), searchExternalMaxDepth)
	}
	if vls.calls.Load() > searchExternalMaxDepth+2 {
		t.Fatalf("ListDirView 调用 %d 次，超过深度上限 %d", vls.calls.Load(), searchExternalMaxDepth)
	}
}

// TestSearch_TagSkipsExternalVolumes：标签是本地卷元数据 ⇒ tag 过滤时不遍历外部卷。
func TestSearch_TagSkipsExternalVolumes(t *testing.T) {
	t.Parallel()
	env, vls, ext := searchEnv(t)
	userAbs, ok := env.tenantFor("alice").Root().Abs("user")
	if !ok {
		t.Fatal("Abs(user) 失败")
	}
	if err := os.MkdirAll(userAbs, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(userAbs, "tagged.txt"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	ext.tree[""] = []ExternalEntry{{Name: "tagged-ext.txt"}}
	before := vls.calls.Load()
	if _, err := env.svc.Search(t.Context(), SearchQuery{Owner: "alice", Tag: "no-such-tag"}); err != nil {
		t.Fatalf("search: %v", err)
	}
	if vls.calls.Load() != before {
		t.Fatalf("tag 过滤不应遍历外部卷（calls %d → %d）", before, vls.calls.Load())
	}
}

// TestSearch_ExternalDisabledByConfig 钉住**显式关闭后不搜远端卷**：
// `volume_state.disable_remote_search: true` 是运维逃生阀（远端桶极大且不需要跨卷搜索时），
// 关闭后即使装配了外部卷也不做递归列举。
//
// 注意语义方向：**默认是开启的**（远端卷文件必须能被搜到，否则用户会误判文件不存在）。
func TestSearch_ExternalDisabledByConfig(t *testing.T) {
	t.Parallel()
	env, _, ext := searchEnv(t)
	env.disableRemoteSearch = true // 显式关闭（逃生阀）
	env.rebuild()

	ext.tree[""] = []ExternalEntry{{Name: "ext-only.txt", Size: 7}}
	res, err := env.svc.Search(t.Context(), SearchQuery{Owner: "alice", Query: "ext-only"})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(res.Files) != 0 {
		t.Fatalf("显式关闭后应不搜远端卷，命中=%d（%+v）", len(res.Files), res.Files)
	}
	// fake 用 gotRel 记录最近一次 ListDir 的 rel（未调用时 Load() 为 nil）。
	if got := ext.gotRel.Load(); got != nil {
		t.Fatalf("显式关闭后应不列举远端卷，实际列举 rel=%v", got)
	}
}

// TestSearch_MultipleExternalVolumesParallel 验证**多外部卷并行遍历**的结果正确性：
// 两个远端卷的命中都要出现（并行任务无丢失），同名目录跨卷只出现一次（合并去重）。
//
// 背景（2026-12 性能优化）：`searchExternalVolumes` 原为串行 `for range vols`
// （O(卷数 × 单卷耗时)），改为并行后必须在合并阶段保持原语义。
func TestSearch_MultipleExternalVolumesParallel(t *testing.T) {
	t.Parallel()
	env, _, ext1 := searchEnv(t)
	// 第二个外部卷（独立目录树）。
	ext2 := &fakeExternalVolume{tree: map[string][]ExternalEntry{
		"": {{Name: "hit-b.txt", Size: 3}},
	}}
	env.enableExternalVolume(t, volume.Volume{Name: "v-ext2", Type: "fakeext"}, ext2)
	env.rebuild()

	ext1.tree[""] = []ExternalEntry{
		{Name: "hit-a.txt", Size: 5},
		{Name: "shared-dir", IsDir: true}, // 两卷同名目录：合并后只出现一次
	}
	ext2.tree[""] = []ExternalEntry{
		{Name: "hit-b.txt", Size: 3},
		{Name: "shared-dir", IsDir: true},
	}

	res, err := env.svc.Search(t.Context(), SearchQuery{Owner: "alice", Query: "hit-"})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	var names []string
	for _, f := range res.Files {
		names = append(names, f.Volume+"/"+f.Name)
	}
	want := map[string]bool{"v-ext/hit-a.txt": true, "v-ext2/hit-b.txt": true}
	if len(res.Files) != len(want) {
		t.Fatalf("命中数 = %d（%v），期望 %d", len(res.Files), names, len(want))
	}
	for _, f := range res.Files {
		if !want[f.Volume+"/"+f.Name] {
			t.Fatalf("非预期命中 %s/%s（全部：%v）", f.Volume, f.Name, names)
		}
	}

	// 同名目录去重：搜索 "shared" 应只出现一次。
	res2, err := env.svc.Search(t.Context(), SearchQuery{Owner: "alice", Query: "shared"})
	if err != nil {
		t.Fatalf("Search(dir): %v", err)
	}
	dirSeen := 0
	for _, f := range res2.Files {
		if f.IsDir && f.Name == "shared-dir" {
			dirSeen++
		}
	}
	if dirSeen != 1 {
		t.Fatalf("同名目录跨卷应只出现一次，实际 %d 次", dirSeen)
	}
}

// TestSearch_ExternalVolumesRunInParallel 钉住**外部卷搜索并行**（性能优化，2026-12）：
// 多远端卷时串行遍历的延迟随卷数线性叠加；改为有界并发（复用 listVolumeConcurrency）后
// 延迟 ≈ 1/N。用 gateLister 的并发峰值观测（无 time.Sleep 固定等待）。
//
// 变异：把 collectExternalHits 改回串行 ⇒ 峰值 1 ⇒ 红。
func TestSearch_ExternalVolumesRunInParallel(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableVolumes(t, "default")
	env.enableWriteDefaults()
	env.enableExternalVolume(t, volume.Volume{Name: "ext-a", Type: "fakeext"}, &fakeExternalVolume{})
	env.enableExternalVolume(t, volume.Volume{Name: "ext-b", Type: "fakeext"}, &fakeExternalVolume{})

	lister := &gateLister{
		gate: newVolGate(2), // 前 2 次列举必须同时在飞 ⇒ 峰值 ≥2
		entries: map[string][]ExternalEntry{
			"ext-a": {{Name: "hit-a.txt", Size: 1}},
			"ext-b": {{Name: "hit-b.txt", Size: 2}},
		},
	}
	env.viewList = lister
	env.rebuild()

	res, err := env.svc.Search(t.Context(), SearchQuery{Owner: "alice", Query: "hit-"})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if peak := lister.peak.Load(); peak < 2 {
		t.Fatalf("外部卷搜索应并行（峰值 ≥2），实测 %d（退化回逐卷串行？）", peak)
	}
	got := map[string]string{}
	for _, f := range res.Files {
		got[f.Name] = f.Volume
	}
	if got["hit-a.txt"] != "ext-a" || got["hit-b.txt"] != "ext-b" {
		t.Fatalf("两卷命中应各自带卷名，got=%v", got)
	}
}

// TestSearch_TruncatedFlagWhenBudgetExhausted 外部卷遍历达到条目预算时必须标 `truncated`。
//
// 背景（2026-12-04 读面契约）：预算截断此前只写 Warn 日志 ⇒ 用户看到「就这些结果」，
// 与「真的只有这些命中」无法区分（读面：没读完的不得显示成读完）。
func TestSearch_TruncatedFlagWhenBudgetExhausted(t *testing.T) {
	t.Parallel()
	env, _, ext := searchEnv(t)
	// 造出超过预算的条目：单目录放 searchExternalMaxEntries+1 个同名匹配文件。
	// 直接构造大切片即可（假后端零成本）。
	entries := make([]ExternalEntry, 0, searchExternalMaxEntries+8)
	for i := 0; i <= searchExternalMaxEntries+4; i++ {
		entries = append(entries, ExternalEntry{Name: "hit-" + strconv.Itoa(i) + ".bin"})
	}
	ext.tree[""] = entries

	res, err := env.svc.Search(t.Context(), SearchQuery{Owner: "alice", Query: "hit-"})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if !res.Truncated {
		t.Fatalf("达到预算上限时必须标 truncated（否则「没读完」= 「只有这些」）；命中 %d 条", len(res.Files))
	}
}

// TestSearch_NotTruncatedWithinBudget 未触达预算时不得误报 truncated。
//
// **必须显式放宽单卷超时**（2026-12-09）：本用例断言的是「条目/深度预算」语义，而默认
// 单卷超时只有 3s —— `-race` + 同包并行重负载下，遍历偶发超过 3s 就会标 truncated，
// 导致本用例假红（实测 `Test Heavy Server (windows, race)` 上出现过 3.03s 失败）。
// 超时语义由 `search_total_timeout_test.go` 单独覆盖，这里把它排除在外。
func TestSearch_NotTruncatedWithinBudget(t *testing.T) {
	t.Parallel()
	env, _, ext := searchEnv(t)
	ext.tree[""] = []ExternalEntry{{Name: "one.bin"}, {Name: "two.bin"}}
	res, err := env.svc.Search(t.Context(), SearchQuery{
		Owner: "alice", Query: ".bin",
		VolumeTimeout: searchExternalVolumeTimeoutMax,
	})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if res.Truncated {
		t.Fatalf("未达预算不应标 truncated: %+v", res)
	}
}

// TestSearch_VolumeFilter 只搜索指定卷（慢卷规避/精确检索）。
func TestSearch_VolumeFilter(t *testing.T) {
	t.Parallel()
	env, _, ext := searchEnv(t)
	ext.tree[""] = []ExternalEntry{{Name: "ext-a.txt"}, {Name: "ext-b.txt"}}
	res, err := env.svc.Search(t.Context(), SearchQuery{Owner: "alice", Query: "ext-", Volume: "v-ext"})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(res.Files) != 2 {
		t.Fatalf("volume 过滤命中 = %d, want 2: %+v", len(res.Files), res.Files)
	}
	for _, f := range res.Files {
		if f.Volume != "v-ext" {
			t.Fatalf("volume 过滤混入其它卷: %+v", f)
		}
	}
}

// TestSearch_CompletesQuicklyWhenWithinBudget 锁定「读完即返回」：完整的 2 条目外部卷遍历
// 必须**远快于**单卷超时（3s）。
//
// 回归背景（2026-12-09，master 上稳定复现）：`walkQueue.pop` 缺少 `<-q.done` 退出路径 ⇒
// 队列结束后空转 worker 一直等到 ctx 超时 ⇒ 每次搜索固定 3s，并把"已读完整卷"误标 truncated。
func TestSearch_CompletesQuicklyWhenWithinBudget(t *testing.T) {
	t.Parallel()
	env, _, ext := searchEnv(t)
	ext.tree[""] = []ExternalEntry{{Name: "one.bin"}, {Name: "two.bin"}}
	start := time.Now()
	// 显式放宽单卷超时：本用例断言的「worker 及时退出」，不是「3s 超时是否触发」。
	res, err := env.svc.Search(t.Context(), SearchQuery{
		Owner: "alice", Query: ".bin",
		VolumeTimeout: searchExternalVolumeTimeoutMax,
	})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if res.Truncated {
		t.Fatalf("未达预算不应标 truncated: %+v", res)
	}
	// 上限取单卷超时的一半（1.5s）：本地 fake 遍历应 <10ms；用 ScaleTimeout 兼容 -race/负载。
	if budget := testutil.ScaleTimeout(1500 * time.Millisecond); elapsed > budget {
		t.Fatalf("完整遍历耗时 %v 超过预算 %v（worker 未及时退出？）", elapsed, budget)
	}
}
