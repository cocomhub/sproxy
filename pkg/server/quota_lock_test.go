// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cocomhub/sproxy/pkg/quota"
)

// newQuotaTestHandlers 构造只装配 quota 懒建所需字段的 Handlers。
//
// `cfgPtr` 必须非 nil：`ensureTenantQuotaLocked` 读 `cfgPtr.Load()`。
func newQuotaTestHandlers() *Handlers {
	var cp atomic.Pointer[Config]
	cp.Store(&Config{})
	return &Handlers{globalPool: quota.NewPool(0), cfgPtr: &cp}
}

// TestQuotaFor_ConcurrentSingleScope 并发懒建只能得到同一 Scope 实例。
//
// 为什么必须有（2026-12-05 拆锁第二步）：去掉 `quotaMu` 后既有用例**全绿**
// （全是串行调用）。而「同 owner 复用同一 Scope」是**语义要求**：
// 每次 new 一个 Scope 会得到独立 `committed` 计数器 ⇒ 配额账本被拆散，
// 多写路径各自记账 ⇒ **超卖**。
func TestQuotaFor_ConcurrentSingleScope(t *testing.T) {
	t.Parallel()
	h := newQuotaTestHandlers()

	const n = 32
	got := make([]*quota.Scope, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func(i int) { defer wg.Done(); got[i] = h.quotaFor("owner1") }(i)
	}
	wg.Wait()

	for i, sc := range got {
		if sc == nil {
			t.Fatalf("goroutine %d 得到 nil Scope（globalPool 已装配）", i)
		}
		if sc != got[0] {
			t.Fatalf("goroutine %d 得到不同 Scope ⇒ 各自独立 committed 计数器 ⇒ 配额超卖", i)
		}
	}
}

// 注：`quotaBucketFor` 走 `Scope.Resolve(segs)`（http route 式最长前缀），
// **不保证**跨调用返回同一子 Scope 实例（Resolve 的实现决定），因此不为它断言实例恒等。
// 真正的语义保证是「同 owner 的功能桶根 Scope 唯一」（见上面的 TestQuotaFor_ConcurrentSingleScope）。
