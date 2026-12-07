// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"sync"
	"testing"
)

// TestEnsureExternalSourceService_ConcurrentInit 锁住「惰性初始化必须并发安全」。
//
// stat/download 热路径会并发调用（真机 windows `-race` 曾报 DATA RACE：
// `externalsource_wiring.go:15` 读 + 另一 goroutine 写同一个字段）。
func TestEnsureExternalSourceService_ConcurrentInit(t *testing.T) {
	t.Parallel()
	h := &Handlers{}
	const n = 16
	got := make([]any, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			got[i] = h.ensureExternalSourceService()
		}(i)
	}
	close(start)
	wg.Wait()
	for i := 1; i < n; i++ {
		if got[i] != got[0] {
			t.Fatalf("并发初始化产生了多个实例：i=%d", i)
		}
	}
	if got[0] == nil {
		t.Fatal("应返回非 nil 服务")
	}
}
