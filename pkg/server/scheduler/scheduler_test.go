// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package scheduler

// scheduler_test.go 覆盖统一任务调度器（roadmap 11.10-H2，设计文档
// docs/archive/2026-09-24-task-scheduler.md §5）：
//  1. Register/Start/Stop 生命周期（计数到 2 → Stop 冻结）；
//  2. panic 恢复（首次 panic 后下个 tick 照常执行）；
//  3. 单飞防重入（长任务阻塞期间并发峰值恒 1）；
//  4. 维护窗口（窗口外 MaintenanceOnly 任务跳过、普通任务照跑；窗口内恢复）；
//  5. FinalRunOnStop（Stop 补跑一次，share「退出前清理」语义）；
//  6. Register 校验（重名/零间隔/空名/缺 Run → error）；
//  7. 维护窗口配置校验与跨午夜解析。
//
// 全部条件等待（testutil.WaitFor / WaitForBool），无固定 sleep（R14 棘轮）。

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/config"

	"github.com/cocomhub/sproxy/pkg/testutil"
)

// TestScheduler_RegisterStartStop 20ms 间隔任务执行 ≥2 次后 Stop，计数冻结。
func TestScheduler_RegisterStartStop(t *testing.T) {
	t.Parallel()
	s := NewScheduler(discardLogger())
	var count atomic.Int64
	if err := s.Register(Task{
		Name:     "tick",
		Interval: 20 * time.Millisecond,
		Run:      func(context.Context) { count.Add(1) },
	}); err != nil {
		t.Fatal(err)
	}
	s.Start()
	testutil.WaitFor(t, 30*time.Second, func() bool { return count.Load() >= 2 }, "任务应至少执行 2 次")
	s.Stop()
	after := count.Load()
	// 负向断言「计数冻结」用 WaitForBool 的「超时 = 合法结果」语义：
	// 60ms 内计数不应再增长（若增长则立即红）。
	if testutil.WaitForBool(60*time.Millisecond, func() bool { return count.Load() > after }) {
		t.Fatalf("Stop 后计数应冻结（after=%d got=%d）", after, count.Load())
	}
}

// TestScheduler_PanicRecovery Run 首次 panic 被 recover，下个 tick 仍执行（计数达 2）。
func TestScheduler_PanicRecovery(t *testing.T) {
	t.Parallel()
	s := NewScheduler(discardLogger())
	var count atomic.Int64
	if err := s.Register(Task{
		Name:     "panic-task",
		Interval: 20 * time.Millisecond,
		Run: func(context.Context) {
			if count.Add(1) == 1 {
				panic("boom")
			}
		},
	}); err != nil {
		t.Fatal(err)
	}
	s.Start()
	testutil.WaitFor(t, 30*time.Second, func() bool { return count.Load() >= 2 }, "panic 后下个 tick 仍应执行")
	s.Stop()
}

// TestScheduler_NoReentrant 长任务（阻塞在 gate）阻塞期间多次 tick 被单飞挡下：
// 执行次数保持 1、并发峰值恒 1。
func TestScheduler_NoReentrant(t *testing.T) {
	t.Parallel()
	s := NewScheduler(discardLogger())
	var (
		runs          atomic.Int64
		concurrent    atomic.Int64
		maxConcurrent atomic.Int64
		gate          = make(chan struct{})
	)
	if err := s.Register(Task{
		Name:     "slow-task",
		Interval: 20 * time.Millisecond,
		Run: func(context.Context) {
			runs.Add(1)
			cur := concurrent.Add(1)
			for {
				m := maxConcurrent.Load()
				if cur <= m || maxConcurrent.CompareAndSwap(m, cur) {
					break
				}
			}
			<-gate // 阻塞制造重入窗口（长于 20ms 间隔）
			concurrent.Add(-1)
		},
	}); err != nil {
		t.Fatal(err)
	}
	s.Start()
	testutil.WaitFor(t, 30*time.Second, func() bool { return runs.Load() >= 1 && concurrent.Load() == 1 }, "任务应进入并阻塞")
	// 阻塞期间多个 tick 应被单飞挡下：执行次数保持 1、并发峰值 1。
	if testutil.WaitForBool(150*time.Millisecond, func() bool { return runs.Load() > 1 }) {
		t.Fatalf("单飞防重入失效：阻塞期间任务又执行了（runs=%d）", runs.Load())
	}
	if got := maxConcurrent.Load(); got != 1 {
		t.Fatalf("并发峰值=%d want 1（单飞 CAS 失效）", got)
	}
	close(gate)
	s.Stop()
}

// TestScheduler_MaintenanceWindow 窗口外 MaintenanceOnly 任务 0 次、非 MaintenanceOnly 照跑；
// 窗口打开后维护任务恢复执行。
func TestScheduler_MaintenanceWindow(t *testing.T) {
	t.Parallel()
	s := NewScheduler(discardLogger())
	var maint atomic.Int64
	var always atomic.Int64
	s.SetMaintenanceWindow(func(time.Time) bool { return false }) // 恒窗口外
	if err := s.Register(Task{
		Name:            "maint",
		Interval:        20 * time.Millisecond,
		MaintenanceOnly: true,
		Run:             func(context.Context) { maint.Add(1) },
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Register(Task{
		Name:     "always",
		Interval: 20 * time.Millisecond,
		Run:      func(context.Context) { always.Add(1) },
	}); err != nil {
		t.Fatal(err)
	}
	s.Start()
	testutil.WaitFor(t, 30*time.Second, func() bool { return always.Load() >= 2 }, "非 MaintenanceOnly 任务窗口外应照跑")
	if got := maint.Load(); got != 0 {
		t.Fatalf("窗口外 MaintenanceOnly 任务不应执行, got %d", got)
	}
	s.SetMaintenanceWindow(func(time.Time) bool { return true }) // 打开窗口
	testutil.WaitFor(t, 30*time.Second, func() bool { return maint.Load() >= 2 }, "窗口内维护任务应执行")
	s.Stop()
}

// TestScheduler_FinalRunOnStop FinalRunOnStop 任务在 Stop 时补跑一次（share 退出前清理语义）。
func TestScheduler_FinalRunOnStop(t *testing.T) {
	t.Parallel()
	s := NewScheduler(discardLogger())
	var count atomic.Int64
	if err := s.Register(Task{
		Name:           "final",
		Interval:       time.Hour, // 1h 间隔在本测试内不可能触发 tick
		FinalRunOnStop: true,
		Run:            func(context.Context) { count.Add(1) },
	}); err != nil {
		t.Fatal(err)
	}
	s.Start()
	s.Stop()
	if got := count.Load(); got != 1 {
		t.Fatalf("FinalRunOnStop 任务 Stop 后应补跑一次, got %d", got)
	}
}

// TestScheduler_RegisterValidation 重名/零间隔/负间隔/空名/缺 Run → error。
func TestScheduler_RegisterValidation(t *testing.T) {
	t.Parallel()
	s := NewScheduler(discardLogger())
	run := func(context.Context) {}
	if err := s.Register(Task{Name: "", Interval: time.Second, Run: run}); err == nil {
		t.Fatal("空任务名应拒绝")
	}
	if err := s.Register(Task{Name: "zero", Interval: 0, Run: run}); err == nil {
		t.Fatal("零间隔应拒绝")
	}
	if err := s.Register(Task{Name: "neg", Interval: -time.Second, Run: run}); err == nil {
		t.Fatal("负间隔应拒绝")
	}
	if err := s.Register(Task{Name: "nilrun", Interval: time.Second}); err == nil {
		t.Fatal("缺 Run 应拒绝")
	}
	if err := s.Register(Task{Name: "ok", Interval: time.Second, Run: run}); err != nil {
		t.Fatalf("合法注册应成功: %v", err)
	}
	if err := s.Register(Task{Name: "ok", Interval: time.Second, Run: run}); err == nil {
		t.Fatal("重名应拒绝")
	}
}

// TestParseMaintenanceWindow 窗口解析：未启用返回 nil（恒执行）；End<=Start 跨午夜；
// 同日窗口正常判定。
func TestParseMaintenanceWindow(t *testing.T) {
	t.Parallel()
	if config.ParseMaintenanceWindow(config.SchedulerConfig{}) != nil {
		t.Fatal("未启用窗口应返回 nil（恒执行，零回归）")
	}
	in := config.ParseMaintenanceWindow(config.SchedulerConfig{MaintenanceWindow: config.MaintenanceWindowConfig{
		Enabled: true, Start: "22:00", End: "06:00",
	}})
	if in == nil {
		t.Fatal("启用窗口应返回非 nil 判定函数")
	}
	for _, tc := range []struct {
		h, m int
		want bool
	}{
		{21, 59, false}, {22, 0, true}, {23, 59, true},
		{0, 0, true}, {5, 59, true}, {6, 0, false},
	} {
		if got := in(time.Date(2026, 9, 24, tc.h, tc.m, 0, 0, time.Local)); got != tc.want {
			t.Fatalf("跨午夜窗口 22:00-06:00 在 %02d:%02d 判定=%v want %v", tc.h, tc.m, got, tc.want)
		}
	}
	in2 := config.ParseMaintenanceWindow(config.SchedulerConfig{MaintenanceWindow: config.MaintenanceWindowConfig{
		Enabled: true, Start: "02:00", End: "04:00",
	}})
	if !in2(time.Date(2026, 9, 24, 3, 0, 0, 0, time.Local)) {
		t.Fatal("同日窗口 02:00-04:00 在 03:00 应判定窗口内")
	}
	if in2(time.Date(2026, 9, 24, 5, 0, 0, 0, time.Local)) {
		t.Fatal("同日窗口 02:00-04:00 在 05:00 应判定窗口外")
	}
}

// discardLogger 返回丢弃输出的 slog.Logger（测试用；本包不再依赖 pkg/server 的测试辅助）。
func discardLogger() *slog.Logger { return slog.New(slog.DiscardHandler) }

// TestScheduler_RegisterAfterStartRuns 锁定（2026-12-01 用户要求）：
// **Start 之后再 Register 的任务必须照常运行**。
//
// 为什么必须（实测事故）：装配层 `RegisterIssuesRetryTask` 在 `RegisterRoutes → initSchedulerTasks
// → scheduler.Start()` **之后**才调用 ⇒ 旧实现（startOnce 只启动当时的 tasks + Register 不补启动）
// 使 `issues-retry` **注册成功但永不运行** ⇒ 291 条 `blob_pending_verify` / `blob_md5_unconverged`
// 长期 open（attempts=0、next_retry_at 全部过期），"上传后 md5 未收敛"被永久掩盖。
func TestScheduler_RegisterAfterStartRuns(t *testing.T) {
	t.Parallel()
	s := NewScheduler(discardLogger())
	var ran atomic.Int32

	// 先注册并启动一个任务（模拟 RegisterRoutes 内部的 initSchedulerTasks）。
	if err := s.Register(Task{
		Name:     "before-start",
		Interval: 10 * time.Millisecond,
		Run:      func(context.Context) { ran.Add(1) },
	}); err != nil {
		t.Fatalf("注册 before-start: %v", err)
	}
	s.Start()
	t.Cleanup(s.Stop)

	// 再注册一个任务（模拟 root.go 稍后的 RegisterIssuesRetryTask）。
	late := &atomic.Int32{}
	if err := s.Register(Task{
		Name:     "after-start",
		Interval: 10 * time.Millisecond,
		Run:      func(context.Context) { late.Add(1) },
	}); err != nil {
		t.Fatalf("Register 在 Start 之后应成功: %v", err)
	}

	// 条件等待（R14 睡眠棘轮：不用 time.Sleep）：两个任务都应至少运行一次。
	if !testutil.WaitForBool(testutil.ScaleTimeout(3*time.Second), func() bool {
		return late.Load() > 0 && ran.Load() > 0
	}) {
		t.Fatalf("Start 之后注册的任务必须运行：before-start=%d after-start=%d（after 应 > 0）",
			ran.Load(), late.Load())
	}
}

// TestScheduler_RegisterAfterStopDoesNotRun 锁定：Stop 之后 Register 不应起 goroutine
// （避免停服阶段新任务"复活"、wg 计数与 Stop 竞态）。
func TestScheduler_RegisterAfterStopDoesNotRun(t *testing.T) {
	t.Parallel()
	s := NewScheduler(discardLogger())
	s.Start()
	s.Stop()

	var ran atomic.Int32
	if err := s.Register(Task{
		Name:     "after-stop",
		Interval: 5 * time.Millisecond,
		Run:      func(context.Context) { ran.Add(1) },
	}); err != nil {
		t.Fatalf("Register 在 Stop 之后仍应返回 nil（记录但不启动）: %v", err)
	}
	// 反向断言：给足观察窗（条件等待「是否曾经运行」）——不用 time.Sleep。
	if testutil.WaitForBool(testutil.ScaleTimeout(200*time.Millisecond), func() bool { return ran.Load() > 0 }) {
		t.Fatalf("Stop 之后注册的任务不应运行，实际运行 %d 次", ran.Load())
	}
}

// TestStop_BoundedWaitingWhenTaskBlocks 任务卡死（忽略 ctx）时 Stop 必须**有界返回**并告警。
//
// 真机背景（2026-12-05）：任务执行体在循环 goroutine 内同步运行，无界 wg.Wait 让进程关停
// 挂死 >120s，只能 kill -9（索引快照失效 ⇒ 下次启动 20–40 分钟）。
func TestStop_BoundedWaitingWhenTaskBlocks(t *testing.T) {
	t.Parallel()
	s := NewScheduler(nil)
	s.stopTimeout = 50 * time.Millisecond
	blocked := make(chan struct{}) // 故意永不关闭（模拟卡在外部 IO）
	// Interval 取极小值：让**循环 goroutine 自己**进入阻塞的 Run —— 这才是真机场景
	// （runOnce 在循环内同步执行，wg.Wait 才会被卡住）。若用 go runOnce 手动触发，
	// 该 goroutine 不在 wg 内 ⇒ 测不出无界等待。
	if err := s.Register(Task{Name: "stuck", Interval: time.Millisecond,
		Run: func(context.Context) { <-blocked }}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	s.Start()
	s.mu.Lock()
	e := s.tasks["stuck"]
	s.mu.Unlock()
	testutil.WaitFor(t, testutil.ScaleTimeout(2*time.Second), func() bool { return e.running.Load() },
		"任务未开始执行（用例前置失败）")

	start := time.Now()
	s.Stop()
	if elapsed := time.Since(start); elapsed > testutil.ScaleTimeout(2*time.Second) {
		t.Fatalf("Stop 应在有界时间内返回，实际 %v", elapsed)
	}
}

// TestStop_CancelsTaskContext Stop 会取消任务 ctx（遵守 ctx 的任务应立即退出）。
func TestStop_CancelsTaskContext(t *testing.T) {
	t.Parallel()
	s := NewScheduler(nil)
	s.stopTimeout = testutil.ScaleTimeout(2 * time.Second)
	started := make(chan struct{})
	exited := make(chan struct{})
	var once sync.Once
	if err := s.Register(Task{Name: "ctx-aware", Interval: time.Millisecond, Run: func(ctx context.Context) {
		once.Do(func() { close(started) })
		<-ctx.Done()
		close(exited)
	}}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	s.Start()
	<-started
	s.Stop()
	select {
	case <-exited:
	case <-time.After(testutil.ScaleTimeout(2 * time.Second)):
		t.Fatal("Stop 后任务 ctx 应被取消并退出")
	}
}
