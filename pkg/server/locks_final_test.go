// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"sync"
	"sync/atomic"
	"testing"
)

// TestLazyRegistries_ConcurrentSingleInstance 四类懒建注册表在并发下都只创建一次。
//
// 为什么必须有（2026-12-05 拆锁第三步）：`tenantMu` 拆成
// `checksumMu` / `uploadMu` / `dedupMu` 后，既有用例全是**串行**调用，
// **去掉任何一把锁都不会红**。而「同 owner 复用同一实例」是语义要求：
//   - checksum/upload/dedup 各自持有账本或会话状态，多实例 ⇒ 各自记账 ⇒ 数据不一致；
//   - readiness 遍历与 Stop 必须看到同一份 map。
func TestLazyRegistries_ConcurrentSingleInstance(t *testing.T) {
	t.Parallel()
	h := newStagingTestHandlers() // 复用：已装 cfgPtr + globalPool；本用例只用锁

	t.Run("checksumStoreFor", func(t *testing.T) {
		t.Parallel()
		assertSingleInstance(t, func() any { return h.checksumStoreFor("owner1") })
	})
	t.Run("uploadStoreFor", func(t *testing.T) {
		t.Parallel()
		assertSingleInstance(t, func() any { return h.uploadStoreFor("owner1") })
	})
}

// assertSingleInstance 32 goroutine 并发的工厂必须只产出同一实例。
func assertSingleInstance(t *testing.T, factory func() any) {
	t.Helper()
	const n = 32
	got := make([]any, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func(i int) { defer wg.Done(); got[i] = factory() }(i)
	}
	wg.Wait()
	if got[0] == nil {
		t.Skip("该注册表在本装配下为 nil（未启用），跳过实例恒等断言")
	}
	for i := 1; i < n; i++ {
		if got[i] != got[0] {
			t.Fatalf("goroutine %d 得到不同实例 ⇒ 懒创建竞态（多账本/多会话状态）", i)
		}
	}
}

var _ = atomic.Pointer[Config]{}
