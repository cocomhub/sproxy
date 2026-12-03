// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// flush.go 是状态库的**合并落盘** worker。
//
// 为什么不再在每次 Commit 同步落盘：状态库是整份 JSON 快照，每次变更都序列化 + fsync
// 会把「一次读回填 / 一次写穿 / 一次访问时间刷新」放大成整库写盘。缓存是加速层，
// 状态库丢失可由启动重建恢复，因此落盘改为**周期合并**：变更只标脏，flusher 每个 tick
// 至多写一次（同一周期内的多条变更合并成一份快照）。
//
// 同步落盘的场景保留：`awaiting_upload` 提交（唯一本地副本，崩溃窗口丢记录的代价是永不补传，
// 见 commitEntry）、收尾 / 运维语义（`Pool.Close`、`PurgePrefix`、`Rebuild`）与核对/补传的
// 状态迁移——它们要么是「唯一副本落盘」，要么是进程退出点，要么是「调用方立即需要结果
// 持久化」的运维入口。
//
// 生命周期：flusher 与**池**同生命周期（`Open` 自动启动、`Close` 停止并做最后一次同步
// 落盘），不依赖装配层额外接线；`StartFlusher`/`StopFlusher` 只供测试与特殊生命周期使用。
package cache

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// DefaultFlushInterval 是合并落盘的默认周期。
//
// 取值折中：太短会把合并收益抹平，太长则崩溃时丢失的 accessAt/LRU 信息更多（条目本身
// 由启动重建按物理文件恢复，最坏只多一次远端核对）。30s 与淘汰周期的量级一致。
const DefaultFlushInterval = 30 * time.Second

// flusherWorker 周期把脏状态库落盘（Start/Stop 幂等）。
type flusherWorker struct {
	pool     *Pool
	interval time.Duration
	// roundHook 在每轮结束后被调用，供测试注入确定性观察点（生产恒为 nil）。
	roundHook func()

	mu      sync.Mutex
	running bool
	cancel  context.CancelFunc
	done    chan struct{}
}

// StartFlusher 启动合并落盘循环（非阻塞）：立即执行一轮，之后按 interval 巡检，ctx 取消
// 或 StopFlusher 时退出。interval<=0 ⇒ DefaultFlushInterval。重复调用为空操作；
// Pool.Open 已自动启动默认周期的 flusher，装配层通常无需再调用（保留给测试/特殊生命周期）。
func (p *Pool) StartFlusher(interval time.Duration) {
	if interval <= 0 {
		interval = DefaultFlushInterval
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	w := p.flusher
	if w == nil {
		w = &flusherWorker{pool: p}
		p.flusher = w
	}
	runCtx, done, started := w.armRunLocked(interval)
	p.mu.Unlock()
	if !started {
		return // 已在运行：空操作
	}
	go w.loop(runCtx, done)
}

// StopFlusher 停止合并落盘循环并等待其 goroutine 退出（幂等；未启动时为空操作）。
func (p *Pool) StopFlusher() {
	p.mu.Lock()
	w := p.flusher
	p.flusher = nil
	p.mu.Unlock()
	if w != nil {
		w.stop()
	}
}

// armRunLocked 在未运行时置位并准备本次运行的句柄（受 w.mu 保护）。started=false 表示
// 已在运行（调用方为无操作）。
func (w *flusherWorker) armRunLocked(interval time.Duration) (context.Context, chan struct{}, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.running {
		return nil, nil, false
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	w.running, w.interval, w.cancel, w.done = true, interval, cancel, done
	return ctx, done, true
}

// stop 取消并等待循环退出（幂等）。
func (w *flusherWorker) stop() {
	w.mu.Lock()
	cancel, done := w.cancel, w.done
	w.cancel, w.done, w.running = nil, nil, false
	w.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// loop 是合并落盘循环：立即执行一轮，之后按 interval 巡检，ctx 取消即退出。
func (w *flusherWorker) loop(ctx context.Context, done chan struct{}) {
	defer close(done)
	w.round()
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.round()
		}
	}
}

// round 执行一轮合并落盘：只在有变更时写盘（无变更 = 空操作，不产生 I/O）。
func (w *flusherWorker) round() {
	if w.roundHook != nil {
		defer w.roundHook()
	}
	if !w.pool.store.Dirty() {
		return
	}
	if err := w.pool.store.Flush(); err != nil {
		slog.Warn("缓存状态库合并落盘失败（缓存是加速层，下个周期重试）", "error", err)
	}
}
