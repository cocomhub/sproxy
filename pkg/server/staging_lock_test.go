// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cocomhub/sproxy/pkg/quota"
)

// TestStagingQuotaScope_ConcurrentSingleInstance 并发懒创建**只能得到同一实例**。
//
// 为什么必须有这条（2026-12-05 拆锁时发现）：`stagingQuotaScope` 的懒建缓存此前由
// `tenantMu` 保护，拆出独立 `stagingMu` 后，**去掉那把锁**既有用例**全绿** ——
// 它们都是串行调用，从未并发触发懒创建。
//
// 而 staging Scope / Tracker 的价值恰恰是**跨请求复用同一实例**（tracker 内含
// `sync.Cond`：每请求新建会得到各自独立的 cond ⇒ 其它请求的 ReleaseUsage 广播
// 唤醒不了等待者，只能干等满 deadline）。所以「并发下只创建一个」是**语义要求**，
// 不是性能优化。
func TestStagingQuotaScope_ConcurrentSingleInstance(t *testing.T) {
	t.Parallel()
	h := newStagingTestHandlers()

	const n = 32
	got := make([]*quota.Scope, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func(i int) { defer wg.Done(); got[i] = h.stagingQuotaScope("owner1") }(i)
	}
	wg.Wait()

	for i, sc := range got {
		if sc == nil {
			t.Fatalf("goroutine %d 得到 nil Scope", i)
		}
		if sc != got[0] {
			t.Fatalf("goroutine %d 得到不同实例 ⇒ 懒创建存在竞态（tracker 的 cond 将无法跨请求广播）", i)
		}
	}
}

// TestStagingQuotaTrackerFor_ConcurrentSingleInstance tracker 同理（含 sync.Cond）。
func TestStagingQuotaTrackerFor_ConcurrentSingleInstance(t *testing.T) {
	t.Parallel()
	h := newStagingTestHandlers()

	const n = 32
	got := make([]any, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func(i int) { defer wg.Done(); got[i] = h.stagingQuotaTrackerFor("owner1") }(i)
	}
	wg.Wait()

	for i := range got {
		if got[i] == nil {
			t.Fatalf("goroutine %d 得到 nil tracker", i)
		}
		if got[i] != got[0] {
			t.Fatalf("goroutine %d 得到不同 tracker 实例 ⇒ cond 无法跨请求广播", i)
		}
	}
}

// newStagingTestHandlers 构造只装配 staging 所需字段的 Handlers。
//
// 注意 `cfgPtr` 必须非 nil：`stagingQuotaScope` 在懒建时读 `cfgPtr.Load()`
// （未配置 ⇒ 零值容量）；直接 `&Handlers{}` 会 nil 解引用。
func newStagingTestHandlers() *Handlers {
	var cp atomic.Pointer[Config]
	cp.Store(&Config{})
	return &Handlers{globalPool: quota.NewPool(0), cfgPtr: &cp}
}
