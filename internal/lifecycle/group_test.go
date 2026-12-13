// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package lifecycle_test

import (
	"sync/atomic"
	"testing"

	"github.com/cocomhub/sproxy/internal/lifecycle"
)

// TestGroup_StopWaitsForAllLoops 锁定核心契约：StopAndWait 返回时**全部**循环已退出
// （这是「停机不等待 ⇒ 关闭期间仍写盘」的直接防线）。
func TestGroup_StopWaitsForAllLoops(t *testing.T) {
	t.Parallel()
	var g lifecycle.Group
	var running atomic.Int32
	const n = 5
	// 每个循环退出前先"卡住"，由测试放行 —— 零 sleep 且能确定性验证「Wait 覆盖收尾」。
	release := make(chan struct{})
	entered := make(chan struct{}, n)
	for i := range n {
		if !g.Go("loop", func(stop <-chan struct{}) {
			running.Add(1)
			<-stop
			entered <- struct{}{}
			<-release // 收尾（模拟写盘）在放行后才完成
			running.Add(-1)
		}) {
			t.Fatalf("第 %d 个循环应启动成功", i)
		}
	}
	if got := g.Len(); got != n {
		t.Fatalf("Len = %d，want %d", got, n)
	}

	stopReturned := make(chan struct{})
	go func() {
		g.StopAndWait()
		close(stopReturned)
	}()
	for range n {
		<-entered // 全部收到停止信号
	}
	select {
	case <-stopReturned:
		t.Fatal("StopAndWait 在循环收尾完成前就返回了（未等待）")
	default:
	}
	close(release) // 放行收尾
	<-stopReturned
	if got := running.Load(); got != 0 {
		t.Fatalf("StopAndWait 返回时仍有 %d 个循环在运行（未等待退出）", got)
	}
	if got := g.Len(); got != 0 {
		t.Fatalf("Stop 后 Len 应为 0，got %d", got)
	}
}

// TestGroup_IdempotentStop 锁定幂等：重复 StopAndWait 不 panic、不阻塞。
func TestGroup_IdempotentStop(t *testing.T) {
	t.Parallel()
	var g lifecycle.Group
	g.Go("a", func(stop <-chan struct{}) { <-stop })
	g.StopAndWait()
	g.StopAndWait() // 第二次：不得 close 已关闭 channel（会 panic）
	g.StopAndWait()
}

// TestGroup_GoAfterStopDoesNotStart 锁定：Stop 之后的 Go 不启动（否则出现"停不掉的循环"，
// 进程退出前仍在写盘）。
func TestGroup_GoAfterStopDoesNotStart(t *testing.T) {
	t.Parallel()
	var g lifecycle.Group
	g.StopAndWait()
	// 契约：已停止的组上 Go **返回 false 且不启动**（返回值即判据，无需等待）。
	if g.Go("late", func(stop <-chan struct{}) { t.Error("Stop 之后不得启动循环") }) {
		t.Fatal("已停止的组上 Go 应返回 false")
	}
}

// TestGroup_NilSafety 锁定零值/nil 安全（判据 42：nil 接收者不得 panic）。
func TestGroup_NilSafety(t *testing.T) {
	t.Parallel()
	var nilGroup *lifecycle.Group
	if nilGroup.Go("x", func(<-chan struct{}) {}) {
		t.Fatal("nil 组上 Go 应返回 false")
	}
	nilGroup.StopAndWait()
	if nilGroup.Len() != 0 {
		t.Fatal("nil 组 Len 应为 0")
	}
	if nilGroup.Names() != nil {
		t.Fatal("nil 组 Names 应为 nil")
	}
	// 零值可用。
	var zero lifecycle.Group
	if !zero.Go("ok", func(stop <-chan struct{}) { <-stop }) {
		t.Fatal("零值 Group 应可用")
	}
	zero.StopAndWait()
}

// TestGroup_Names 锁定登记序（诊断用；关闭顺序 = 登记序）。
func TestGroup_Names(t *testing.T) {
	t.Parallel()
	var g lifecycle.Group
	for _, name := range []string{"rotation", "mirror", "tier"} {
		n := name
		g.Go(n, func(stop <-chan struct{}) { <-stop })
	}
	got := g.Names()
	want := []string{"rotation", "mirror", "tier"}
	if len(got) != len(want) {
		t.Fatalf("Names = %v，want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Names[%d] = %q，want %q（须为登记序）", i, got[i], want[i])
		}
	}
	g.StopAndWait()
}
