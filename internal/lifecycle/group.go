// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package lifecycle 提供**后台循环的唯一登记点**：启动即登记，停止统一 close + wait。
//
// 为什么需要（Phase 5 / K1，2026-12-13 实测）：装配层此前为每个后台循环手写
// `xxxStop chan struct{}` + `xxxWg sync.WaitGroup` 两个字段，并在三处分别接线
// （启动处 make+Go、关闭处 `if x != nil { close(x) }`、Close 处 `x.Wg.Wait()`）——
// 6 组循环 ⇒ 12 个字段 + 6 段关闭分支 + 5 行 Wait。**新增一个循环 = 2 字段 + 3 处接线**，
// 漏一处就是**停机竞态**（关闭返回时 goroutine 仍在写盘），而这类缺陷只在关机瞬间出现，
// 常规测试几乎抓不到。
//
// 本包把「启动 / 停止 / 等待」收敛为一次登记：
//
//	g.Go("mirror", func(stop <-chan struct{}) { runMirror(stop) })
//	…
//	g.StopAndWait()   // 幂等；Stop 之后再 Go 不会再启动
//
// 设计约束：
//   - **只用标准库**（chan/WaitGroup/sync），零业务依赖 ⇒ 任何层可消费；
//   - **幂等**：重复 StopAndWait 安全（关多路复用器已关闭的 channel 会 panic，故用 once）；
//   - **Stop 后不再启动**：`Go` 在已 Stop 的组上直接返回（不启动 goroutine，避免"停不掉的循环"）；
//   - **不 panic 传播**：goroutine 内的 panic 由调用方自理（本包不吞 panic —— 吞掉会让
//     "本该崩溃的 bug"变成静默挂起）；如需恢复，由 fn 内部 defer recover。
package lifecycle

import (
	"sync"
)

// Group 是一组可停止的后台循环（零值可用；不可复制）。
type Group struct {
	mu     sync.Mutex
	loops  []*loop
	closed bool
}

// loop 是单个已登记循环。
type loop struct {
	name string
	stop chan struct{}
	wg   sync.WaitGroup
}

// Go 启动一个后台循环并登记。fn 收到本循环专属的 stop 通道，应在收到关闭信号后返回。
//
// 若组已停止（`StopAndWait` 已调用过），**不启动**并直接返回 false —— 避免"停不掉的循环"。
func (g *Group) Go(name string, fn func(stop <-chan struct{})) bool {
	if g == nil || fn == nil {
		return false
	}
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return false
	}
	l := &loop{name: name, stop: make(chan struct{})}
	l.wg.Add(1)
	g.loops = append(g.loops, l)
	g.mu.Unlock()

	go func() {
		defer l.wg.Done()
		fn(l.stop)
	}()
	return true
}

// StopAndWait 关闭全部 stop 通道并等待全部 goroutine 退出（幂等）。
//
// 关闭顺序 = 登记顺序（先登记的循环先收到停止信号）；等待在全部 close 之后统一进行，
// 因此循环之间**不保证**按登记顺序退出（需要严格顺序时由调用方自行编排，本包不猜测）。
func (g *Group) StopAndWait() {
	if g == nil {
		return
	}
	g.mu.Lock()
	if g.closed {
		loops := g.loops
		g.mu.Unlock()
		waitAll(loops)
		return
	}
	g.closed = true
	loops := g.loops
	g.loops = nil
	for _, l := range loops {
		close(l.stop)
	}
	g.mu.Unlock()
	waitAll(loops)
}

// Len 返回已登记循环数（诊断/测试用；已 Stop 的组返回 0）。
func (g *Group) Len() int {
	if g == nil {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.loops)
}

// Names 返回已登记循环名（按登记序；诊断用）。
func (g *Group) Names() []string {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]string, 0, len(g.loops))
	for _, l := range g.loops {
		out = append(out, l.name)
	}
	return out
}

// waitAll 等待全部循环退出。
func waitAll(loops []*loop) {
	for _, l := range loops {
		l.wg.Wait()
	}
}
