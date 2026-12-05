// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// scheduler.go 是**统一任务调度器**（roadmap 11.10-H2，设计文档
// docs/archive/2026-09-24-task-scheduler.md）：
//   - 注册周期任务（唯一名 + 间隔 > 0 校验），Start 为每个任务起一个 goroutine
//     （ticker + stopCh，与既有 versionGCLoop/trashGCLoop 同构）；
//   - 维护窗口：MaintenanceOnly 任务在窗口外跳过（未配窗口 = 恒执行，零回归）；
//   - 单飞防重入：长任务阻塞期间多余 tick 被 CAS 挡下并 Warn；
//   - panic 恢复：任务 panic 记 Error 日志，循环存活（下个 tick 照常）；
//   - 优雅关闭：Stop 关 stopCh → wg.Wait；FinalRunOnStop 任务补跑一次
//     （share「退出前清理」语义）。
//
// 迁移对象：cleanupUploadingFilesLoop / versionGCLoop / trashGCLoop / ShareStore.cleanupLoop。
// 间隔/行为默认值 1:1 保留（见 routes.go 装配），零回归。

package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

// defaultStopTimeout 是 Stop 等待在跑任务的默认时限。
//
// 取值权衡：正常任务一次 tick 通常 < 数秒；设为 20s 足以让「恰好正在跑」的常规任务收尾，
// 又不至于让关停拖过 http.Server.Shutdown(30s) 的总预算。
const defaultStopTimeout = 20 * time.Second

// TaskFunc 任务执行体。ctx 由调度器提供：**Stop 时会被取消** ⇒ 长任务应检查 ctx 并尽快退出
// （不检查也不会让停服无限挂起：Stop 的等待是**有界**的，超时后放弃等待并告警）。
type TaskFunc func(ctx context.Context)

// Task 是注册到 Scheduler 的周期任务描述。
type Task struct {
	// Name 是唯一任务名（重名 Register 报错）。
	Name string
	// Interval 是周期（必须 > 0，防 0 间隔忙循环）。
	Interval time.Duration
	// Run 是任务执行体（必须非 nil）。
	Run TaskFunc
	// MaintenanceOnly 为 true 时仅在维护窗口内执行（未配窗口 = 恒执行）。
	MaintenanceOnly bool
	// FinalRunOnStop 为 true 时 Stop 补跑一次（share「退出前清理」语义）。
	FinalRunOnStop bool
}

// taskEntry 是已注册任务的运行时状态。
type taskEntry struct {
	t       Task
	running atomic.Bool // 单飞防重入：true = 上次运行未结束，跳过本 tick
}

// Scheduler 是统一周期任务调度器。
type Scheduler struct {
	mu     sync.Mutex
	tasks  map[string]*taskEntry
	logger *slog.Logger

	stopCh    chan struct{}
	stopOnce  sync.Once
	finalOnce sync.Once
	startOnce sync.Once
	wg        sync.WaitGroup

	// started / stopped 受 mu 保护（与 Register 的"补启动"判定互斥）：
	//   - started=true 后 Register 必须**立即启动**新任务（否则永不运行——2026-12-01 实测事故）；
	//   - stopped=true 后 Register 只记录不启动（不在停服阶段"复活"goroutine）。
	started bool
	stopped bool

	// taskCtx / taskCancel 是任务执行体的统一 ctx：Stop 时取消，让遵守 ctx 的长任务尽快退出。
	//nolint:containedctx // 调度器生命周期与进程同寿；该 ctx 只用于「Stop 时取消在跑任务」
	taskCtx    context.Context // NOSONAR: S8242 — 长驻上下文，设计保留（生命周期=进程）
	taskCancel context.CancelFunc
	// stopTimeout 是 Stop **等待在跑任务的时限**（默认 defaultStopTimeout）。
	// 为什么必须有界：任务执行体是同步的（runOnce 在循环 goroutine 内），若某任务卡在
	// 外部 IO（网盘列举 / 全卷审计，实测可达数十分钟），无界 wg.Wait 会让进程**关停挂死**
	// ——真机两次部署均 >120s 不退出，只能 kill -9（连带索引快照失效、下次启动 20–40 分钟）。
	stopTimeout time.Duration

	// inWindow 是维护窗口判定（nil = 关闭窗口，恒执行）。SetMaintenanceWindow 设置。
	inWindow func(time.Time) bool
}

// NewScheduler 创建调度器（logger nil 时用 slog.Default 兜底）。
func NewScheduler(logger *slog.Logger) *Scheduler {
	if logger == nil {
		logger = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Scheduler{
		tasks:       make(map[string]*taskEntry),
		logger:      logger,
		stopCh:      make(chan struct{}),
		taskCtx:     ctx,
		taskCancel:  cancel,
		stopTimeout: defaultStopTimeout,
	}
}

// Register 注册一个周期任务。校验 Name 非空、Interval > 0、Run 非 nil、不重名。
//
// **Start 之后注册的任务会立即启动**（2026-12-01 用户要求）：此前 startOnce 只启动
// Start 当时的任务集合，而装配层 `RegisterIssuesRetryTask` 在 `initSchedulerTasks → Start`
// **之后**才调用 ⇒ `issues-retry` 注册成功但永不运行 ⇒ 「上传后 md5 未收敛」的待办事项
// （blob_md5_unconverged / blob_pending_verify）积压 291 条、attempts 恒 0。
// 现在：已 Start 且未 Stop ⇒ Register 内并发安全地补启动；Stop 后 ⇒ 仅记录不启动。
func (s *Scheduler) Register(t Task) error {
	if t.Name == "" {
		return errors.New("scheduler: 任务名不能为空")
	}
	if t.Interval <= 0 {
		return fmt.Errorf("scheduler: 任务 %q 间隔必须 > 0（got %v）", t.Name, t.Interval)
	}
	if t.Run == nil {
		return fmt.Errorf("scheduler: 任务 %q 缺 Run 执行体", t.Name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, dup := s.tasks[t.Name]; dup {
		return fmt.Errorf("scheduler: 任务 %q 重复注册", t.Name)
	}
	e := &taskEntry{t: t}
	s.tasks[t.Name] = e
	// ★ 已 Start 且未 Stop ⇒ 必须补启动（转"永不运行的任务"为正常运行）。
	// wg.Add 必须持锁执行，与 Stop 的 stopped 置位互斥（避免 Wait 之后再 Add 的误用）。
	if s.started && !s.stopped {
		s.wg.Add(1)
		go s.runLoop(e)
	}
	return nil
}

// SetMaintenanceWindow 设置维护窗口判定函数（nil = 关闭窗口，恒执行，默认零回归）。
// 可在运行中重复调用（测试窗口切换；装配层在 Start 前设置一次）。
func (s *Scheduler) SetMaintenanceWindow(in func(time.Time) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inWindow = in
}

// windowEnabled 返回当前维护窗口判定函数（nil = 恒执行）。
func (s *Scheduler) windowEnabled() func(time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inWindow
}

// Start 为全部已注册任务起 goroutine。幂等（sync.Once）。
// **Start 之后再 Register 的任务会立即启动**（见 Register 注释）。
func (s *Scheduler) Start() {
	s.startOnce.Do(func() {
		s.mu.Lock()
		s.started = true
		entries := make([]*taskEntry, 0, len(s.tasks))
		for _, e := range s.tasks {
			entries = append(entries, e)
		}
		s.mu.Unlock()
		for _, e := range entries {
			s.wg.Add(1)
			go s.runLoop(e)
		}
	})
}

// Stop 停止全部任务 goroutine，FinalRunOnStop 任务补跑一次。幂等。
//
// **有界等待**（2026-12-05 真机修复）：任务执行体在循环 goroutine 内同步运行，若卡在外部 IO
// （网盘列举 / 全卷审计）则无界 `wg.Wait()` 会把**进程关停挂死**（实测两次部署 >120s 不退出，
// 只能 kill -9 ⇒ 索引快照失效 ⇒ 下次启动 20–40 分钟）。现在：
//  1. 先取消 taskCtx（遵守 ctx 的长任务尽快退出）；
//  2. 最多等 `stopTimeout`；超时则**放弃等待并告警**（列出仍在跑的任务名）；
//  3. 再补跑 FinalRunOnStop 任务（各自在超时预算内，失败/超时只记日志）。
func (s *Scheduler) Stop() {
	s.stopOnce.Do(func() {
		s.mu.Lock()
		s.stopped = true // 与 Register 的补启动判定互斥（Stop 后不再起新 goroutine）
		s.mu.Unlock()
		close(s.stopCh)
	})
	s.taskCancel()
	if !s.waitLoops(s.stopTimeout) {
		s.logger.Warn("scheduler: 停止超时，放弃等待仍在运行的任务（其工作可能被中断）",
			"timeout", s.stopTimeout.String(), "running", s.runningTaskNames())
	}
	s.finalOnce.Do(func() {
		s.mu.Lock()
		entries := make([]*taskEntry, 0, len(s.tasks))
		for _, e := range s.tasks {
			entries = append(entries, e)
		}
		s.mu.Unlock()
		for _, e := range entries {
			if e.t.FinalRunOnStop {
				s.runFinalBounded(e)
			}
		}
	})
}

// waitLoops 在 timeout 内等待全部任务循环退出；返回 false 表示超时。
func (s *Scheduler) waitLoops(timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

// runningTaskNames 返回仍在执行的任务名（仅超时告警用，便于定位是谁卡住）。
func (s *Scheduler) runningTaskNames() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, 4)
	for name, e := range s.tasks {
		if e.running.Load() {
			out = append(out, name)
		}
	}
	return out
}

// runFinalBounded 在 stopTimeout 内补跑一次 FinalRunOnStop 任务（超时只告警）。
func (s *Scheduler) runFinalBounded(e *taskEntry) {
	done := make(chan struct{})
	go func() {
		s.runOnce(e)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(s.stopTimeout):
		s.logger.Warn("scheduler: 退出前补跑任务超时，已放弃", "task", e.t.Name, "timeout", s.stopTimeout.String())
	}
}

// runLoop 是每个任务的 goroutine 形状（与既有循环同构：ticker + stopCh）：
// 窗口判断在 t.C 分支内 continue（下 tick 再查）。
func (s *Scheduler) runLoop(e *taskEntry) {
	defer s.wg.Done()
	ticker := time.NewTicker(e.t.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case now := <-ticker.C:
			if e.t.MaintenanceOnly {
				if in := s.windowEnabled(); in != nil && !in(now) {
					continue // 窗口外跳过，下 tick 再查
				}
			}
			s.runOnce(e)
		}
	}
}

// runOnce 执行单次任务：单飞 CAS 防重入 + panic 恢复（循环存活）。
func (s *Scheduler) runOnce(e *taskEntry) {
	if !e.running.CompareAndSwap(false, true) {
		s.logger.Warn("scheduler task skip: 上次运行未结束", "task", e.t.Name)
		return
	}
	defer e.running.Store(false)
	defer func() {
		if r := recover(); r != nil {
			s.logger.Error("scheduler task panic", "task", e.t.Name, "panic", r)
		}
	}()
	e.t.Run(s.taskCtx)
}
