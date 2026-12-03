// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

// stats_test.go 钉住缓存池进程内指标（任务 17）：命中/未命中在读写路径上被真实计数、
// 命中延迟直方图桶对齐，池状态快照（盘用量/按卷状态/awaiting_upload 原因）可渲染。

import (
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// TestCachedFS_ReadStatsCountMissThenHit 锁定：首次回源记 miss，二次本地读记 hit；
// 命中延迟直方图只随命中增长。
func TestCachedFS_ReadStatsCountMissThenHit(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	cfs, err := cache.NewCachedFS(newFakeFS(map[string][]byte{
		"alice/user/a.bin": []byte("hello"),
	}), pool, cache.FSOptions{Volume: "vol"})
	if err != nil {
		t.Fatalf("NewCachedFS: %v", err)
	}

	readAll(t, cfs, "alice/user/a.bin")
	first := pool.Stats()
	if first.Misses != 1 || first.Hits != 0 {
		t.Fatalf("首次读 stats = %+v, want misses=1 hits=0", first)
	}
	if first.HitLatencyCount != 0 {
		t.Fatalf("未命中不应记录命中延迟：%+v", first)
	}
	if len(first.HitLatencyBuckets) != len(cache.HitLatencyNanosThresholds)+1 {
		t.Fatalf("直方图桶数 = %d, want %d", len(first.HitLatencyBuckets), len(cache.HitLatencyNanosThresholds)+1)
	}

	readAll(t, cfs, "alice/user/a.bin")
	second := pool.Stats()
	if second.Hits != 1 || second.Misses != 1 {
		t.Fatalf("二次读 stats = %+v, want hits=1 misses=1", second)
	}
	if second.HitLatencyCount != second.Hits || second.HitLatencySumNanos < 0 {
		t.Fatalf("命中延迟样本 = %+v, want count=hits", second)
	}
}

// TestPool_VolumeStatsClassifiesAwaitingUploadReasons 锁定 awaiting_upload 原因分解与状态字节。
func TestPool_VolumeStatsClassifiesAwaitingUploadReasons(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	for _, e := range []cache.Entry{
		{Owner: "alice", Volume: "vol", Path: "alice/user/clean.bin", Size: 1, State: cache.StateClean},
		{Owner: "alice", Volume: "vol", Path: "alice/user/re.bin", Size: 2, State: cache.StateAwaitingUpload, RemoteExisted: true},
		{Owner: "alice", Volume: "vol", Path: "alice/user/rb.bin", Size: 3, State: cache.StateAwaitingUpload, Rebuilt: true},
		{Owner: "alice", Volume: "vol", Path: "alice/user/nh.bin", Size: 4, State: cache.StateAwaitingUpload},
		{Owner: "alice", Volume: "vol", Path: "alice/user/up.bin", Size: 5, State: cache.StateAwaitingUpload, LocalHash: "abcd"},
	} {
		if err := pool.Commit(e); err != nil {
			t.Fatalf("Commit(%s): %v", e.Path, err)
		}
	}
	vs, ok := pool.VolumeStatsOf("vol")
	if !ok {
		t.Fatal("VolumeStatsOf(vol) 未返回该卷")
	}
	if vs.Entries != 5 || vs.Bytes != 15 {
		t.Fatalf("entries/bytes = %d/%d, want 5/15", vs.Entries, vs.Bytes)
	}
	if vs.Clean != 1 || vs.CleanBytes != 1 || vs.AwaitingUpload != 4 || vs.AwaitingUploadBytes != 14 {
		t.Fatalf("state buckets = %+v", vs)
	}
	want := map[cache.AwaitingUploadReason]int{
		cache.AwaitingUploadReasonRemoteExisted: 1,
		cache.AwaitingUploadReasonRebuilt:       1,
		cache.AwaitingUploadReasonMissingHash:   1,
		cache.AwaitingUploadReasonPendingUpload: 1,
	}
	for reason, n := range want {
		if vs.AwaitingUploadByReason[reason] != n {
			t.Fatalf("reason %s = %d, want %d (%+v)", reason, vs.AwaitingUploadByReason[reason], n, vs.AwaitingUploadByReason)
		}
	}

	// 聚合结果按状态库 generation 缓存：新增条目必须让下一次读到新值（不能返回陈旧缓存）。
	if err := pool.Commit(cache.Entry{
		Owner: "alice", Volume: "vol", Path: "alice/user/late.bin", Size: 6, State: cache.StateClean,
	}); err != nil {
		t.Fatalf("Commit(late): %v", err)
	}
	vs2, _ := pool.VolumeStatsOf("vol")
	if vs2.Entries != 6 || vs2.Bytes != 21 || vs2.Clean != 2 || vs2.CleanBytes != 7 {
		t.Fatalf("新增条目后 stats = %+v, want entries=6 bytes=21 clean=2", vs2)
	}
	// 上次返回的切片是独立副本：调用方改动不得污染缓存。
	first := pool.VolumeStats()
	if len(first) != 1 {
		t.Fatalf("VolumeStats len = %d", len(first))
	}
	first[0].Volume = "mutated"
	if got, _ := pool.VolumeStatsOf("vol"); got.Volume != "vol" {
		t.Fatalf("缓存被调用方改动污染：%q", got.Volume)
	}
}

// TestPool_StorageUsageReportsAccounting 锁定盘用量快照与记账一致。
func TestPool_StorageUsageReportsAccounting(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	if err := pool.Commit(cache.Entry{
		Owner: "alice", Volume: "vol", Path: "alice/user/a.bin", Size: 7, State: cache.StateClean,
	}); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	usage := pool.StorageUsage()
	if len(usage) != 1 {
		t.Fatalf("storages = %+v, want 1", usage)
	}
	if usage[0].Used != 7 || usage[0].MaxBytes <= 0 || usage[0].Unavailable {
		t.Fatalf("storage usage = %+v", usage[0])
	}
	if usage[0].Root == "" {
		t.Fatal("已打开盘应回显根目录")
	}
}
