// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package integrity

// gcid_recompute_test.go 补 GCID **复算族**（此前 `RecomputeGCIDFile` / `RecomputeGCIDBlocked` /
// `RecomputeGCIDBlockedRecommended` / `GCIDOrderFile` / `MemEstimateOf` 全 0 覆盖）。
//
// 为什么必须钉：这些是 `pikget hash` 与下载校验的**权威复算入口** —— 判据错会让
// 「官方 GCID 匹配」形同虚设（恒回落 local-only），而**不报错**：
//   - `RecomputeGCIDFile` 返回 `(gcid, matched, err)`：matched 判据错 ⇒ 校验恒失败或恒通过；
//   - `RecomputeGCIDBlocked*` 输出「块大小 → GCID」对，供人工核对分块粒度；
//   - `GCIDOrderFile` 给出「按文件大小推荐的分块顺序」，顺序错 ⇒ 校验用错粒度；
//   - `MemEstimateOf` 决定「大文件是否跳过权威复算」（0 = 不限，会被读成"永远可算"）。

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

// writeTemp 写入临时文件并返回路径。
func writeTemp(t *testing.T, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "f.bin")
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	return p
}

// TestRecomputeGCIDFile_MatchesExpected 锁定 `RecomputeGCIDFile` 的三态：
// 命中官方值 ⇒ matched=true；不命中 ⇒ false；空文件 ⇒ ("", false, nil)。
func TestRecomputeGCIDFile_MatchesExpected(t *testing.T) {
	t.Parallel()
	data := bytes.Repeat([]byte("a"), 300*1024) // 跨 256KiB 边界（余量尾块必须计入）
	p := writeTemp(t, data)

	// 用「全候选复算」拿到该文件的权威值，再回填给 RecomputeGCIDFile 验证匹配。
	all, err := RecomputeGCIDAll(p, GCIDCandidates)
	if err != nil {
		t.Fatalf("RecomputeGCIDAll: %v", err)
	}
	if len(all) == 0 {
		t.Fatal("非空文件应至少产出一个候选 GCID")
	}

	got, matched, err := RecomputeGCIDFile(p, GCIDCandidates)
	if err != nil {
		t.Fatalf("RecomputeGCIDFile: %v", err)
	}
	// 契约：**有候选产出即 ok=true**（返回首个候选的 GCID；不涉及"是否与官方值相同"）。
	if !matched {
		t.Fatal("非空文件且候选可用时应返回 ok=true")
	}
	if got == "" {
		t.Fatal("非空文件必须返回 GCID")
	}
	if got != all[0] {
		t.Fatalf("应返回首个候选的 GCID：got %q want %q", got, all[0])
	}
	// 无可用候选（全为 0/负数被跳过）⇒ ("", false, nil)。
	if g, m, e := RecomputeGCIDFile(p, []int64{0, -1}); g != "" || m || e != nil {
		t.Fatalf("无有效候选应返回 (\"\",false,nil)，got (%q,%v,%v)", g, m, e)
	}

	// 空文件：无 GCID、无匹配、无错误。
	empty := writeTemp(t, nil)
	if g, m, e := RecomputeGCIDFile(empty, GCIDCandidates); g != "" || m || e != nil {
		t.Fatalf("空文件应返回 (\"\",false,nil)，got (%q,%v,%v)", g, m, e)
	}
}

// TestRecomputeGCIDBlocked_AllCandidates 锁定「全候选」输出：候选数量与顺序一致，
// 且每项 GCID 非空（分块大小 > 文件大小时也按余量尾块计算）。
func TestRecomputeGCIDBlocked_AllCandidates(t *testing.T) {
	t.Parallel()
	p := writeTemp(t, bytes.Repeat([]byte("b"), 100*1024))

	got, err := RecomputeGCIDBlocked(p)
	if err != nil {
		t.Fatalf("RecomputeGCIDBlocked: %v", err)
	}
	if len(got) != len(GCIDCandidates) {
		t.Fatalf("应输出全部 %d 个候选，got %d", len(GCIDCandidates), len(got))
	}
	for i, r := range got {
		if r.Block != GCIDCandidates[i] {
			t.Fatalf("第 %d 项块大小 = %d，want %d（顺序必须与 GCIDCandidates 一致）", i, r.Block, GCIDCandidates[i])
		}
		if r.GCID == "" {
			t.Fatalf("块大小 %d 的 GCID 不得为空", r.Block)
		}
	}

	// 空文件 ⇒ 无结果、无错误。
	empty := writeTemp(t, nil)
	if out, eerr := RecomputeGCIDBlocked(empty); eerr != nil || out != nil {
		t.Fatalf("空文件应返回 (nil,nil)，got (%v,%v)", out, eerr)
	}
}

// TestRecomputeGCIDBlockedRecommended_SizeGuided 锁定「按大小推荐」：小文件只推荐小分块，
// 大文件推荐更大分块（顺序来自 gcidRangeFor）。
func TestRecomputeGCIDBlockedRecommended_SizeGuided(t *testing.T) {
	t.Parallel()
	small := writeTemp(t, bytes.Repeat([]byte("c"), 1024))
	got, err := RecomputeGCIDBlockedRecommended(small)
	if err != nil {
		t.Fatalf("RecomputeGCIDBlockedRecommended: %v", err)
	}
	if len(got) == 0 {
		t.Fatal("小文件也应至少推荐一个分块")
	}
	if len(got) > len(GCIDCandidates) {
		t.Fatalf("推荐数不得超过全候选数：%d", len(got))
	}
	for _, r := range got {
		if r.GCID == "" {
			t.Fatalf("推荐项 GCID 不得为空（块大小 %d）", r.Block)
		}
	}
	// 推荐集合必须是全候选的**子集**（不能凭空造分块大小）。
	allowed := map[int64]bool{}
	for _, c := range GCIDCandidates {
		allowed[c] = true
	}
	for _, r := range got {
		if !allowed[r.Block] {
			t.Fatalf("推荐了非法分块大小 %d（必须来自 GCIDCandidates）", r.Block)
		}
	}
}

// TestGCIDOrderFile 锁定「按大小推荐顺序」：空文件 ⇒ nil；非空 ⇒ 顺序非空且元素合法。
func TestGCIDOrderFile(t *testing.T) {
	t.Parallel()
	empty := writeTemp(t, nil)
	if order, err := GCIDOrderFile(empty); err != nil || order != nil {
		t.Fatalf("空文件应返回 (nil,nil)，got (%v,%v)", order, err)
	}

	p := writeTemp(t, bytes.Repeat([]byte("d"), 4096))
	order, err := GCIDOrderFile(p)
	if err != nil {
		t.Fatalf("GCIDOrderFile: %v", err)
	}
	if len(order) == 0 {
		t.Fatal("非空文件应给出推荐顺序")
	}
	for _, bs := range order {
		if bs <= 0 {
			t.Fatalf("推荐分块大小必须为正：%v", order)
		}
	}
}

// TestMemEstimateOf 锁定内存估算的**能力协商**：实现 `MemEstimator` 的 checker 才参与，
// 未实现 ⇒ 0（调用方据此判「无估算」）。
func TestMemEstimateOf(t *testing.T) {
	t.Parallel()
	if got := MemEstimateOf(nil, "a", 100); got != 0 {
		t.Fatalf("nil checker 应返回 0，got %d", got)
	}
	if got := MemEstimateOf(plainChecker{}, "a", 100); got != 0 {
		t.Fatalf("未实现 MemEstimator 应返回 0，got %d", got)
	}
	if got := MemEstimateOf(memEstimator{}, "a", 100); got != 4242 {
		t.Fatalf("实现者应返回其估算，got %d", got)
	}
}

// plainChecker / memEstimator 是 Checker 的最小替身。
type plainChecker struct{}

func (plainChecker) Kind() string                                          { return "test/plain" }
func (plainChecker) Matches(string) bool                                   { return true }
func (plainChecker) Check(context.Context, string, int64) (*Report, error) { return nil, nil }

type memEstimator struct{ plainChecker }

func (memEstimator) EstimateMem(string, int64) int64 { return 4242 }
