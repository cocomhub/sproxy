// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package testutil

// freeaddr.go 提供「给 e2e 子进程选一个可用回环端口」的分配器。
//
// 背景（2026-12 实测 flake）：各 e2e 用例普遍用「`net.Listen("127.0.0.1:0")` 拿端口 →
// 立即 Close → 把 addr 传给子进程」的写法。这在**同一进程内并发**时不稳定：系统在 Close
// 之后可能立刻把同一端口再次分配给另一个 `:0` 请求 ⇒ 两个用例拿到相同 addr ⇒ 后启动者
// 报 `bind: Only one usage of each socket address`（CI 上 `TestE2E_MeshNode_Discovery`
// 等因此间歇失败）。
//
// 本分配器做两件事：
//  1. **进程内去重**：已发出的端口不再发出（消除上述主因）；
//  2. 每次发出前真实 `listen` 一次验证可用。
//
// 仍然存在「Close 到子进程 bind 之间被**其它进程**抢占」的窗口（跨进程无法根除），
// 故调用方仍应把启动失败视为可重试（见各 e2e harness 的就绪等待）。
//
// 可测试化（项目规则 7b）：分配器是**实例**（`NewFreeAddrAllocator` 可注入 `pick`），
// 包级 `FreeLoopbackAddr` 只是默认实例的便捷入口 ⇒ 测试用本地实例即可并行，不替换全局。

import (
	"fmt"
	"net"
	"sync"
	"testing"
)

// freeAddrMaxAttempts 是单次分配的尝试上限（去重 + 系统分配失败都计入）。
const freeAddrMaxAttempts = 200

// FreeAddrAllocator 分配不重复的回环地址（并发安全）。
type FreeAddrAllocator struct {
	mu   sync.Mutex
	used map[int]bool
	pick func() (int, error)
}

// NewFreeAddrAllocator 用指定的端口选取函数构造分配器（测试注入用；传 nil 用默认实现）。
func NewFreeAddrAllocator(pick func() (int, error)) *FreeAddrAllocator {
	if pick == nil {
		pick = pickEphemeralPort
	}
	return &FreeAddrAllocator{used: map[int]bool{}, pick: pick}
}

// Next 返回一个 `127.0.0.1:<port>` 地址：确保可 bind 且**本分配器从未发出过**。
// 失败（连续尝试耗尽）即 `tb.Fatalf`。
func (a *FreeAddrAllocator) Next(tb testing.TB) string {
	tb.Helper()
	addr, err := a.NextOrError()
	if err != nil {
		tb.Fatalf("%v", err)
	}
	return addr
}

// NextOrError 同 Next，但返回 error —— 供**非测试上下文**（如 test/chaos 的节点启动）使用。
func (a *FreeAddrAllocator) NextOrError() (string, error) {
	for range freeAddrMaxAttempts {
		port, err := a.pick()
		if err != nil || port <= 0 {
			continue
		}
		a.mu.Lock()
		if a.used[port] {
			a.mu.Unlock()
			continue // 本进程已发出过 ⇒ 换一个（关键去重）
		}
		a.used[port] = true
		a.mu.Unlock()
		return fmt.Sprintf("127.0.0.1:%d", port), nil
	}
	return "", fmt.Errorf("找不到可用回环端口（尝试 %d 次）", freeAddrMaxAttempts)
}

// Release 归还端口（子进程已退出、端口不再需要独占时调用；可选）。
func (a *FreeAddrAllocator) Release(addr string) {
	_, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return
	}
	var port int
	if _, serr := fmt.Sscanf(portStr, "%d", &port); serr != nil {
		return
	}
	a.mu.Lock()
	delete(a.used, port)
	a.mu.Unlock()
}

// pickEphemeralPort 经 `listen :0` 取一个当前可用的端口（取到即关闭）。
func pickEphemeralPort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	tcpAddr, ok := l.Addr().(*net.TCPAddr)
	port := 0
	if ok {
		port = tcpAddr.Port
	}
	if cerr := l.Close(); cerr != nil {
		return 0, cerr
	}
	if !ok {
		return 0, fmt.Errorf("非 TCP 地址: %v", l.Addr())
	}
	return port, nil
}

// defaultFreeAddrs 是包级默认分配器（生产/测试共用的便捷入口）。
var defaultFreeAddrs = NewFreeAddrAllocator(nil)

// FreeLoopbackAddr 返回一个「可 bind 且本进程内未发出过」的回环地址。
//
// 替换既有写法：
//
//	l, err := net.Listen("tcp", "127.0.0.1:0"); addr := l.Addr().String(); l.Close()
//
// ⇒ `addr := testutil.FreeLoopbackAddr(t)`
func FreeLoopbackAddr(tb testing.TB) string {
	tb.Helper()
	return defaultFreeAddrs.Next(tb)
}

// FreeLoopbackAddrOrError 同 FreeLoopbackAddr，但返回 error（非测试上下文用）。
func FreeLoopbackAddrOrError() (string, error) { return defaultFreeAddrs.NextOrError() }
