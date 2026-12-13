// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package asyncjob

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// Timeout 是后台维护任务的总时限（覆盖上千次外部 CLI 往返；超时即失败而非无限挂起）。
const Timeout = 2 * time.Hour

// Job[T] 是一次**后台**维护任务的状态（孤儿审计 / 元数据审计 / 卷刷新共用）。
//
// 为什么必须异步（2026-11-20 生产实测）：审计要对每个容器列举、并读取/解密每个 file meta，
// 生产卷约 1800 次**外部 CLI 往返**（BaiduPCS-Go 每次 1–3 s）⇒ 同步 HTTP 请求必然超过客户端超时。
//
// 语义：同一卷+同一类审计**单飞**（运行中重复调用只返回状态）；结果缓存到下次 `refresh=1`。
type Job[T any] struct {
	mu        sync.Mutex
	running   bool
	startedAt time.Time
	endedAt   time.Time
	result    T
	err       string
	// errValue 是原始错误（`err` 是它的文案）：调用方据此判**类型**——
	// 例如 `sync.ErrUnsupported` ⇒ 501「不支持」，而其余失败 ⇒ 503「失败」。
	// 只存字符串会把「不支持」与「真失败」混为一谈（2026-12-13 修）。
	errValue error
	// done 在本次任务结束时关闭（供测试/调用方等待，无需轮询睡眠）。
	done chan struct{}
}

// auditJobState 是任务状态的只读快照。
type State[T any] struct {
	Running   bool
	StartedAt time.Time
	EndedAt   time.Time
	Result    T
	Err       string
	// ErrValue 是 `Err` 的原始错误（nil = 无错误）。判类型用 `errors.Is`。
	ErrValue error
}

func (j *Job[T]) Snapshot() State[T] {
	j.mu.Lock()
	defer j.mu.Unlock()
	return State[T]{Running: j.running, StartedAt: j.startedAt, EndedAt: j.endedAt,
		Result: j.result, Err: j.err, ErrValue: j.errValue}
}

// Start 在后台启动任务（已在跑 ⇒ 直接返回，不重复启动）。
func (j *Job[T]) Start(name string, run func(context.Context) (T, error), logger *slog.Logger) {
	j.mu.Lock()
	if j.running {
		j.mu.Unlock()
		return
	}
	j.running = true
	j.done = make(chan struct{})
	j.startedAt = time.Now()
	j.endedAt = time.Time{}
	j.err = ""
	j.errValue = nil
	j.mu.Unlock()

	go func() {
		// 后台任务用独立 ctx：客户端断开不得中断审计（否则永远拿不到结果）。
		ctx, cancel := context.WithTimeout(context.Background(), Timeout)
		defer cancel()
		started := time.Now()
		res, err := run(ctx)
		elapsed := time.Since(started)
		j.mu.Lock()
		j.running = false
		j.endedAt = time.Now()
		if err != nil {
			j.err = err.Error()
			j.errValue = err
		} else {
			j.result = res
		}
		close(j.done)
		j.mu.Unlock()
		if logger == nil {
			return
		}
		if err != nil {
			logger.Warn(name+"失败", "elapsed", elapsed.String(), "err", err)
			return
		}
		logger.Info(name+"完成", "elapsed", elapsed.String())
	}()
}

// WaitDone 等待本次任务结束（超时返回 false）。不轮询、不睡眠。
func (j *Job[T]) WaitDone(timeout time.Duration) bool {
	j.mu.Lock()
	done := j.done
	j.mu.Unlock()
	if done == nil {
		return true
	}
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}
