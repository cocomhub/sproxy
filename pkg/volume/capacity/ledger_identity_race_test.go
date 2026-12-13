// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package capacity

// ledger_identity_race_test.go 锁定「账本身份惰性初始化」的并发安全。
//
// 缺陷形态（2026-12-13 由 uservolume 建卷用例实测命中）：`acquireLedgerMergeLock`
// 用**裸 nil 判定**做惰性初始化，而 `WrapStorageVolume` 会被并发调用（启动期多卷同时
// 装配 / 运行期用户并发建卷）⇒ `-race` 报 DATA RACE（读写 ledgerMergeBase / ledgerMergeLock）。
//
// 修复后用本用例守护：多 goroutine 同时抢锁不得报 race，且结果必须一致
// （第一次成功后所有调用都应看到「已持有」）。

import (
	"sync"
	"testing"
)

// TestAcquireLedgerMergeLock_Concurrent 并发抢合并锁：不得 data race，结论一致。
func TestAcquireLedgerMergeLock_Concurrent(t *testing.T) {
	t.Parallel()
	const n = 16
	results := make([]bool, n)
	var wg sync.WaitGroup
	wg.Add(n)
	for i := range n {
		go func(i int) {
			defer wg.Done()
			results[i] = acquireLedgerMergeLock()
		}(i)
	}
	wg.Wait()
	// 一致性：要么全部成功，要么全部失败（同一进程内共享同一把锁句柄）。
	first := results[0]
	for i, got := range results {
		if got != first {
			t.Fatalf("并发结果必须一致：results[0]=%v results[%d]=%v", first, i, got)
		}
	}
	// 再次调用（已初始化路径）必须与首次一致，且不改变结论。
	if got := acquireLedgerMergeLock(); got != first {
		t.Fatalf("重复调用结论应稳定：first=%v got=%v", first, got)
	}
}

// TestStableLedgerNodeID_Concurrent 并发取节点身份：sync.Once 保护 ⇒ 稳定且无 race。
func TestStableLedgerNodeID_Concurrent(t *testing.T) {
	t.Parallel()
	const n = 8
	ids := make([]string, n)
	var wg sync.WaitGroup
	wg.Add(n)
	for i := range n {
		go func(i int) {
			defer wg.Done()
			ids[i] = stableLedgerNodeID("testhost")
		}(i)
	}
	wg.Wait()
	for i := 1; i < n; i++ {
		if ids[i] != ids[0] {
			t.Fatalf("节点身份必须稳定：ids[0]=%q ids[%d]=%q", ids[0], i, ids[i])
		}
	}
	if ids[0] == "" {
		t.Fatal("节点身份不得为空（空串会让分片名退化为 -pid 形态，重启即新分片）")
	}
}
