// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

// bgloop.go 是「可启停后台循环」的**唯一起停实现**。
//
// 为什么收敛（2026-12-05）：池里三个后台 worker（淘汰 `EvictWorker` / 合并落盘
// `flusherWorker` / 核对 `VerifyWorker`）各自声明一组 `mu/running/cancel/done` 字段，并各写
// 一份**逐字相同**的「取消 + 等 goroutine 退出」逻辑。停循环是最容易写错的一类代码
// （漏置 running 会拒重启、漏等 done 会与下一轮并发、漏判 nil 会 panic 在未启动路径）
// ⇒ 三份副本意味着三处独立出错的机会。

import (
	"context"
	"sync"
)

// bgLoop 是后台循环的启停句柄（零值可用）。
//
// 使用约定：
//   - 启动前调 `arm(ctx)`：可重复调用，**未运行时**返回 (runCtx, done, true)，调用方在
//     拿到 true 后 `go loop(runCtx, done)`；已在运行时返回 (nil, nil, false)（空操作）。
//   - 停止调 `stop()`：幂等；未启动为空操作；**会等 goroutine 真正退出**（done 关闭）。
type bgLoop struct {
	mu      sync.Mutex
	running bool
	cancel  context.CancelFunc
	done    chan struct{}
}

// arm 在未运行时准备本次运行的句柄（`parent` 必填；需要无父 ctx 时由调用方传
// `context.Background()` —— 本函数**不接受 nil**，避免静默兜底掩盖「忘了传 ctx」）。
//
// 返回 started=false 表示已在运行（调用方应视为空操作）。
func (b *bgLoop) arm(parent context.Context) (runCtx context.Context, done chan struct{}, started bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.running {
		return nil, nil, false
	}
	runCtx, cancel := context.WithCancel(parent)
	done = make(chan struct{})
	b.running, b.cancel, b.done = true, cancel, done
	return runCtx, done, true
}

// begin 置位 running（未运行时），返回 alreadyRunning=true 表示此前已在运行。
//
// 供「判重与置位必须在同一临界区」的调用方（VerifyWorker.beginRun：并发 StartVerify 只有一个
// 能把 running 从 false 翻到 true）。
func (b *bgLoop) begin() (alreadyRunning bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.running {
		return true
	}
	b.running = true
	return false
}

// armLocked 为一次运行准备 cancel/done（调用方须已通过 begin 置位）。
func (b *bgLoop) armLocked(parent context.Context) (context.Context, chan struct{}) {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	b.mu.Lock()
	b.cancel, b.done = cancel, done
	b.mu.Unlock()
	return ctx, done
}

// stop 取消并等待循环退出（幂等；未启动为空操作）。
func (b *bgLoop) stop() {
	b.mu.Lock()
	cancel, done := b.cancel, b.done
	b.cancel, b.done, b.running = nil, nil, false
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// clearRun 在循环退出时复位 running（仅当 done 仍是本次运行的句柄 ⇒ 避免把新循环的状态清掉）。
func (b *bgLoop) clearRun(done chan struct{}) {
	b.mu.Lock()
	if b.done == done {
		b.running, b.cancel, b.done = false, nil, nil
	}
	b.mu.Unlock()
}

// isRunning 报告循环是否在跑（供 `Status` 类只读查询；受 b.mu 保护）。
func (b *bgLoop) isRunning() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.running
}
