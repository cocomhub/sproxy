// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

// bgloop_test.go 钉住「可启停后台循环」句柄的语义（2026-12-05 收敛为唯一实现）。
//
// 三个 worker（淘汰 / 合并落盘 / 核对）此前各写一份同样的停循环逻辑；这里锁住三条不变量：
//  1. `stop()` 幂等，且**等待** goroutine 真正退出（done 关闭后才返回）；
//  2. `arm()` 重复调用返回 started=false（不得起第二个循环）；
//  3. `clearRun(done)` 只在 done 仍是本次句柄时复位 —— 否则会把**新**循环的状态清掉。

import (
	"context"
	"testing"
	"time"
)

func TestBgLoop_StopWaitsForGoroutine(t *testing.T) {
	t.Parallel()
	var b bgLoop
	ctx, done, started := b.arm(context.Background())
	if !started {
		t.Fatal("首次 arm 应返回 started=true")
	}
	exited := make(chan struct{})
	go func() { defer close(done); defer close(exited); <-ctx.Done() }()

	// 重复 arm 必须拒绝（否则会起第二个循环并发跑）。
	if _, _, again := b.arm(context.Background()); again {
		t.Fatal("重复 arm 必须 started=false")
	}

	b.stop()
	select {
	case <-exited:
	default:
		t.Fatal("stop() 必须在 goroutine 退出后才返回")
	}
	// 幂等：再次 stop 为空操作（不 panic、不阻塞）。
	b.stop()
	if b.isRunning() {
		t.Fatal("stop 后 running 必须为 false")
	}
}

func TestBgLoop_ClearRunOnlyResetsOwnRun(t *testing.T) {
	t.Parallel()
	var b bgLoop
	ctx1, done1, _ := b.arm(context.Background())
	go func() { defer close(done1); <-ctx1.Done() }() // 模拟循环：ctx 取消 ⇒ close(done)
	// 模拟「旧循环被 stop 后立刻又 arm 了新一轮」：此时旧循环的 clearRun 不得复位新状态。
	b.stop()
	ctx2, done2, ok := b.arm(context.Background())
	if !ok {
		t.Fatal("stop 后应可重新 arm")
	}
	go func() { defer close(done2); <-ctx2.Done() }()
	b.clearRun(done1) // 旧句柄：不得影响新一轮
	if !b.isRunning() {
		t.Fatal("旧 done 的 clearRun 不得清掉新循环状态")
	}
	b.clearRun(done2)
	if b.isRunning() {
		t.Fatal("本次 done 的 clearRun 应复位 running")
	}
}

func TestBgLoop_BackgroundParent(t *testing.T) {
	t.Parallel()
	var b bgLoop
	ctx, done, started := b.arm(context.Background())
	if !started || ctx == nil {
		t.Fatal("Background 父 ctx 应成功 arm")
	}
	go func() { defer close(done); <-ctx.Done() }()
	b.stop()
}

func TestBgLoop_BeginAndArmLocked(t *testing.T) {
	t.Parallel()
	var b bgLoop
	if b.begin() {
		t.Fatal("首次 begin 应返回 alreadyRunning=false")
	}
	if !b.begin() {
		t.Fatal("再次 begin 应返回 alreadyRunning=true")
	}
	ctx, done := b.armLocked(context.Background())
	if ctx == nil || done == nil {
		t.Fatal("armLocked 应返回 ctx 与 done")
	}
	go func() { defer close(done); <-ctx.Done() }()
	b.stop()
	// 超时护栏：stop 已 join，这里无需等待。
	_ = time.Now()
}
