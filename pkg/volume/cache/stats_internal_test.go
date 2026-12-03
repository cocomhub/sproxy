// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

// stats_internal_test.go 钉住 P2-11：`VolumeStats`/`VolumeStatsOf` 按状态库**条目集代数**
// （Generation）缓存，而纯读命中只推进 accessAt（`Store.UpdateAccess` 不推进主 rev，见波 1
// 的 P1-6 修复）。因此持续纯读之后的连续两次 `VolumeStats` 只重建一次（`/metrics` 的 15s
// 抓取与运维 API 不会每次 O(N) 重建）。

import "testing"

// TestPool_VolumeStatsNotInvalidatedByPureAccess 锁定纯读不使按卷统计缓存失效。
//
// 反向约束（真实条目变化必须让缓存失效）由外部测试
// `TestPool_VolumeStatsClassifiesAwaitingUploadReasons` 的「新增条目后读到新值」覆盖。
func TestPool_VolumeStatsNotInvalidatedByPureAccess(t *testing.T) {
	t.Parallel()
	pool, store, target := newPerfPool(t, 3)
	before := store.Metrics().SnapshotCalls

	for i := range 50 {
		store.UpdateAccess(target.entry.Ref(), int64(1000+i))
	}
	if got := store.Metrics().SnapshotCalls; got != before {
		t.Fatalf("UpdateAccess 不得触发全表快照：%d → %d", before, got)
	}
	first := pool.VolumeStats()
	second := pool.VolumeStats()
	if len(first) == 0 || len(second) != len(first) {
		t.Fatalf("VolumeStats 结果异常：first=%d second=%d", len(first), len(second))
	}
	if got := store.Metrics().SnapshotCalls; got != before+1 {
		t.Fatalf("连续两次 VolumeStats 只应重建一次：SnapshotCalls %d → %d", before, got)
	}
	if _, ok := pool.VolumeStatsOf("v"); !ok {
		t.Fatal("VolumeStatsOf(v) 未命中")
	}
	if got := store.Metrics().SnapshotCalls; got != before+1 {
		t.Fatalf("VolumeStatsOf 应复用同一缓存：SnapshotCalls %d → %d", before, got)
	}
}
