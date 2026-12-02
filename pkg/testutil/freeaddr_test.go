// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package testutil

// freeaddr_test.go 锁定端口分配器的两条不变量：
//  1. **进程内去重**：选取函数重复给出同一端口时，必须跳过（否则并发用例拿到同一 addr）；
//  2. **可 bind**：发出的地址能真实绑定（不是凭空构造）。

import (
	"errors"
	"net"
	"testing"
)

// TestFreeAddrAllocator_SkipsAlreadyUsed 选取函数连给同一端口 ⇒ 必须跳到下一个。
func TestFreeAddrAllocator_SkipsAlreadyUsed(t *testing.T) {
	t.Parallel()
	ports := []int{12345, 12345, 12346}
	idx := 0
	a := NewFreeAddrAllocator(func() (int, error) {
		if idx >= len(ports) {
			return 0, errors.New("exhausted")
		}
		p := ports[idx]
		idx++
		return p, nil
	})

	if got := a.Next(t); got != "127.0.0.1:12345" {
		t.Fatalf("第一次应取 12345, got %s", got)
	}
	if got := a.Next(t); got != "127.0.0.1:12346" {
		t.Fatalf("重复端口必须跳过，应取 12346, got %s（未去重 ⇒ 并发用例会撞端口）", got)
	}
}

// TestFreeAddrAllocator_ConcurrentUnique 并发分配不产生重复地址。
func TestFreeAddrAllocator_ConcurrentUnique(t *testing.T) {
	t.Parallel()
	a := NewFreeAddrAllocator(nil)
	const n = 64
	results := make([]string, n)
	var wg runGroup
	for i := range n {
		wg.add(1)
		go func(i int) {
			defer wg.done()
			results[i] = a.Next(t)
		}(i)
	}
	wg.wait()

	seen := make(map[string]bool, n)
	for _, addr := range results {
		if seen[addr] {
			t.Fatalf("并发分配出现重复地址 %s", addr)
		}
		seen[addr] = true
	}
}

// TestFreeLoopbackAddr_Bindable 默认入口返回的地址可真实绑定。
func TestFreeLoopbackAddr_Bindable(t *testing.T) {
	t.Parallel()
	addr := FreeLoopbackAddr(t)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("分配器给出的地址不可绑定 %s: %v", addr, err)
	}
	if cerr := ln.Close(); cerr != nil {
		t.Fatalf("关闭监听: %v", cerr)
	}
}

// runGroup 是最小 WaitGroup 别名（避免与 sync 包名在测试里混淆）。
type runGroup struct {
	doneCh chan struct{}
	count  int
}

func (g *runGroup) add(n int) {
	if g.doneCh == nil {
		g.doneCh = make(chan struct{}, n)
	}
	g.count += n
}

func (g *runGroup) done() { g.doneCh <- struct{}{} }

func (g *runGroup) wait() {
	for range g.count {
		<-g.doneCh
	}
}
