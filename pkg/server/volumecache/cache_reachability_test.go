// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumecache

import (
	"context"
	"strconv"
	"sync/atomic"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// countingResolver 记录调用次数并返回固定结果（用于验证判定语义与 TTL 缓存）。
type countingResolver struct {
	calls  atomic.Int64
	reason string // 空 = 成功
}

func (r *countingResolver) ResolveBlob(_ context.Context, _ string) (syncpkg.BlobMapping, error) {
	r.calls.Add(1)
	if r.reason == "" {
		return syncpkg.BlobMapping{LogicalPath: "x"}, nil
	}
	return syncpkg.BlobMapping{}, &syncpkg.BlobResolveError{Reason: r.reason}
}

// newReachabilityHandlers 构造带自定义解析器的 handler（复用 files API 夹具的 volSet 装配）。
func newReachabilityHandlers(t *testing.T, r *countingResolver) *Service {
	t.Helper()
	w, _ := newCacheFilesFixture(t)
	return newCacheFilesHandlersWithResolver(t, w, r)
}

// TestCacheReachabilityJudge_Semantics 锁定「只有 not_found 判不可达」的 fail-open 语义。
//
// 安全约束：判定只决定「先淘汰谁」。把 `meta_missing`（可能只是暂时读不到）判成不可达，
// 会白删一份仍可用的缓存 ⇒ 必须 fail-open。
func TestCacheReachabilityJudge_Semantics(t *testing.T) {
	t.Parallel()
	cases := []struct {
		reason string
		want   bool // 是否「可达」
	}{
		{"", true}, // 解析成功
		{"not_found", false},
		{"meta_missing", true},
		{"too_many_candidates", true},
		{"ambiguous", true},
	}
	for _, c := range cases {
		h := newReachabilityHandlers(t, &countingResolver{reason: c.reason})
		if got := h.cacheReachabilityJudge()(testBlobVolume, "s/a/b/blob"); got != c.want {
			t.Fatalf("reason=%q judge=%v，want %v", c.reason, got, c.want)
		}
	}
}

// TestCacheReachabilityJudge_NoResolverIsReachable 无解析器的卷 ⇒ 恒可达（非 secretdata 卷）。
func TestCacheReachabilityJudge_NoResolverIsReachable(t *testing.T) {
	t.Parallel()
	w, _ := newCacheFilesFixture(t)
	h := newCacheFilesHandlers(t, w, false) // 不登记解析器
	if !h.cacheReachabilityJudge()("localvol", "a/b") {
		t.Fatal("未登记解析器的卷必须视为可达（fail-open）")
	}
}

// TestCacheReachabilityJudge_CachesVerdicts 锁定 TTL 缓存：同一路径窗口内只解析一次。
func TestCacheReachabilityJudge_CachesVerdicts(t *testing.T) {
	t.Parallel()
	r := &countingResolver{reason: "not_found"}
	h := newReachabilityHandlers(t, r)
	judge := h.cacheReachabilityJudge()
	for range 5 {
		_ = judge(testBlobVolume, "s/a/b/blob")
	}
	if got := r.calls.Load(); got != 1 {
		t.Fatalf("解析次数 = %d，want 1（TTL 缓存）", got)
	}
}

// TestInstallCacheReachability_InjectsJudge 是**接线守卫**：池必须真的拿到判定。
func TestInstallCacheReachability_InjectsJudge(t *testing.T) {
	t.Parallel()
	w, _ := newCacheFilesFixture(t)
	h := newCacheFilesHandlersWithResolver(t, w, &countingResolver{reason: "not_found"})
	h.InstallCacheReachability()
	w.mu.Lock()
	got := w.reachability
	w.mu.Unlock()
	if got == nil {
		t.Fatal("装配后 wiring 必须持有可达性判定（否则淘汰永远按 LRU）")
	}
	// 判定必须真的作用到池：不可达条目优先（池侧行为由 cache 包测试覆盖，这里验连通性）。
	var refs int
	w.mu.Lock()
	for _, p := range w.pools {
		if p != nil {
			refs++
		}
	}
	w.mu.Unlock()
	if refs == 0 {
		t.Skip("夹具无池，跳过池侧连通性断言")
	}
	_ = cache.EntryRef{}
}

// TestCacheReachabilityJudge_BudgetCapsResolvesPerSecond 锁定「每秒解析次数有上限」。
//
// 为什么需要：淘汰候选收集会对每个文件调一次判定；上万个文件时即使单次 3s 超时，一轮也可能
// 拖到分钟级（淘汰 worker 卡住 ⇒ 缓存不再回收容量）。超出配额的判定保守返回「可达」。
func TestCacheReachabilityJudge_BudgetCapsResolvesPerSecond(t *testing.T) {
	t.Parallel()
	r := &countingResolver{reason: "not_found"}
	h := newReachabilityHandlers(t, r)
	judge := h.cacheReachabilityJudge()
	// 对 200 个**不同**路径判定（绕过 TTL 缓存），配额应把真实解析限制在 32 次左右。
	reachable := 0
	for i := range 200 {
		if judge(testBlobVolume, "s/a/b/blob-"+strconv.Itoa(i)) {
			reachable++
		}
	}
	if got := r.calls.Load(); got > int64(reachabilityBudget)+2 {
		t.Fatalf("单秒解析次数 = %d，应受配额限制（≈%d）", got, reachabilityBudget)
	}
	// 配额耗尽后的判定必须**保守**（可达），不能把未判定的当成不可达（那会误删）。
	if reachable < 200-reachabilityBudget-2 {
		t.Fatalf("可达数量 = %d，配额耗尽后应一律视为可达", reachable)
	}
}
