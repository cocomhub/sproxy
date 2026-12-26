// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package jobreg

import (
	"sync"
	"sync/atomic"
	"testing"
)

// TestGetOrCreate_SingleFlight 同一 key 并发只创建一次（单飞语义）。
func TestGetOrCreate_SingleFlight(t *testing.T) {
	t.Parallel()
	r := New()
	var created atomic.Int32
	mk := func() any { created.Add(1); return &struct{ n int }{} }

	const n = 32
	var wg sync.WaitGroup
	got := make([]any, n)
	for i := range n {
		wg.Add(1)
		go func(i int) { defer wg.Done(); got[i] = r.GetOrCreate("k", mk) }(i)
	}
	wg.Wait()
	if c := created.Load(); c != 1 {
		t.Fatalf("mkdir 执行 %d 次，期望 1（单飞失效 ⇒ 并发会重复启动昂贵扫描）", c)
	}
	for i := 1; i < n; i++ {
		if got[i] != got[0] {
			t.Fatalf("不同 goroutine 拿到不同实例（i=%d）", i)
		}
	}
}

// TestGetOrCreate_DistinctKeys 不同 key 得到不同实例。
func TestGetOrCreate_DistinctKeys(t *testing.T) {
	t.Parallel()
	r := New()
	a := r.GetOrCreate("volA|meta", func() any { return &struct{ n int }{} })
	b := r.GetOrCreate("volB|meta", func() any { return &struct{ n int }{} })
	if a == b {
		t.Fatal("不同 key 复用同一实例（会把两个卷的审计结果混在一起）")
	}
	if r.Len() != 2 {
		t.Fatalf("Len = %d，期望 2", r.Len())
	}
}

// TestNilRegistry_NilSafe nil 容器也返回对象（不缓存），不 panic。
func TestNilRegistry_NilSafe(t *testing.T) {
	t.Parallel()
	var r *Registry
	if got := r.GetOrCreate("k", func() any { return 42 }); got != 42 {
		t.Fatalf("nil 容器 GetOrCreate = %v，期望 42", got)
	}
	if r.Len() != 0 {
		t.Fatalf("nil 容器 Len = %d，期望 0", r.Len())
	}
	if _, ok := r.Get("k"); ok {
		t.Fatal("nil 容器 Get 应返回 ok=false")
	}
}

// TestRegistryGet 只读查询：不存在/已创建（同实例）两种情况。
func TestRegistryGet(t *testing.T) {
	t.Parallel()
	r := New()
	if _, ok := r.Get("missing"); ok {
		t.Fatal("未创建的 key 应返回 ok=false")
	}
	obj := r.GetOrCreate("k", func() any { return &struct{ n int }{} })
	got, ok := r.Get("k")
	if !ok || got != obj {
		t.Fatalf("Get 应返回 GetOrCreate 的同一实例: ok=%v got=%v want=%v", ok, got, obj)
	}
}
