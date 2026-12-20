// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"sync"
	"time"
)

// stage_lookahead.go —— **动态前瞻调度器**（2026-10-25 用户设计）。
//
// 设计（用户裁定）：
//   - 维护「读进度水位」与「未下载窗口数 ≥ lookAhead」的不变式；
//   - lookAhead 初始 = 1；消费快（客户端 1s > 1 窗）⇒ 增加；慢 ⇒ 回落；
//   - 每触发一个窗口下载，顺带把「读水位 + lookAhead」范围内**未下载**的窗口入队
//     （维持未下载窗口数 ≥ lookAhead ⇒ 读取永远有预取缓冲）；
//   - 带宽感知：窗口 4MiB @ 带宽 8MB/s = 0.5s/窗；客户端若 1s 消费 2 窗 ⇒ lookAhead
//     增至 2，预取维持 2 窗领先。
//
// 实现：读路径在每次窗口读取后调用 `noteRead(windowIdx)` 推进水位；调度器按水位+
// lookAhead 把未下载窗口交给下载队列。下载完成回调 `noteReady` 更新未下载计数。

// lookAheadConfig 是前瞻调度的参数。
type lookAheadConfig struct {
	// MinLookAhead 是初始/最小未下载窗口数（=1）。
	MinLookAhead int
	// MaxLookAhead 是最大前瞻窗口数（带宽上限：窗口 4MiB × Max ≤ 网盘突发缓冲）。
	MaxLookAhead int
	// WindowBytes 是单窗字节（用于速率计算）。
	WindowBytes int64
}

// defaultLookAheadConfig 返回默认前瞻参数（窗口 4MiB；1..8 窗）。
func defaultLookAheadConfig() lookAheadConfig {
	return lookAheadConfig{
		MinLookAhead: 1,
		MaxLookAhead: 16,
		WindowBytes:  stageWindowTargetBytes,
	}
}

// lookAheadTracker 是动态前瞻的状态机（并发安全；纯内存，无需持久化）。
type lookAheadTracker struct {
	cfg lookAheadConfig

	mu sync.Mutex
	// readWatermark 是已读窗口序号（0-based，按 planCacheWindows 输出顺序）。
	readWatermark int
	// inflightIdx 记录正在下载的窗口序号（防重复入队）。
	inflightIdx map[int]struct{}
	// totalWindows 是当前文件的窗口总数（planFor 后更新）。
	totalWindows int
	// lookAhead 是动态前瞻值（初始 MinLookAhead）。
	lookAhead int
	// now 是时钟函数（默认 time.Now；测试构造后注入以确定性验证速率口径）。
	now func() time.Time
	// lastRead 是上一次**消费新窗口**的时刻（用于速率估计）。
	lastRead time.Time
	// rateEma 是消费速率的指数平均（窗/秒）。
	rateEma float64
}

// newLookAheadTracker 构造前瞻跟踪器。
func newLookAheadTracker(cfg lookAheadConfig) *lookAheadTracker {
	if cfg.MinLookAhead <= 0 {
		cfg.MinLookAhead = 1
	}
	if cfg.MaxLookAhead < cfg.MinLookAhead {
		cfg.MaxLookAhead = cfg.MinLookAhead
	}
	return &lookAheadTracker{
		cfg:           cfg,
		inflightIdx:   map[int]struct{}{},
		readWatermark: -1,
		lookAhead:     cfg.MinLookAhead,
		now:           time.Now,
	}
}

// noteRead 记录一次窗口消费（客户端读了一个窗口）：推进水位 + 更新消费速率 + 动态前瞻。
// 返回「本次读后应入队的未下载窗口数」（供调用方调度下载）。
func (t *lookAheadTracker) noteRead(windowIdx int) []int {
	t.mu.Lock()
	defer t.mu.Unlock()
	if windowIdx <= t.readWatermark {
		// 同一窗口内的多个 blocklet 读不是「窗口消费」：不更新速率/前瞻，
		// 否则 4MiB 窗内的 16 次 256KiB 读会把首个请求即拉满 MaxLookAhead，
		// 整文件窗口并发抢带宽（40MiB 冷流在每个窗口边界等待）。
		return nil
	}
	now := t.now()
	if windowIdx > t.readWatermark+1 && t.readWatermark >= 0 {
		// 跳读：水位推进到 max，但不把跳过的窗口当消费样本。
		t.lastRead = time.Time{}
	}
	t.readWatermark = windowIdx
	t.observeWindow(now)
	return t.toEnqueueLocked()
}

// observeWindow 在消费新窗口时更新速率 EMA 并调整前瞻值。
func (t *lookAheadTracker) observeWindow(now time.Time) {
	if !t.lastRead.IsZero() {
		if dt := now.Sub(t.lastRead); dt > 0 && dt < 10*time.Second {
			rate := 1.0 / dt.Seconds()
			if t.rateEma == 0 {
				t.rateEma = rate
			} else {
				t.rateEma = 0.7*t.rateEma + 0.3*rate
			}
		}
	}
	t.lastRead = now
	t.adjustLookAhead()
}

// adjustLookAhead 按消费速率平滑调整前瞻：快速每窗 +1，慢速 -1（夹在 Min/Max）。
// 不在单次跳变到 int(rate)+1：瞬时突发会把大量窗口同时塞进下载并发，
// 在有限带宽上反而拉长当前窗口的首次可用时间（边界尖峰）。
func (t *lookAheadTracker) adjustLookAhead() {
	switch {
	case t.rateEma > 1.0 && t.lookAhead < t.cfg.MaxLookAhead:
		t.lookAhead++
	case t.rateEma > 0 && t.rateEma <= 1.0 && t.lookAhead > t.cfg.MinLookAhead:
		t.lookAhead--
	}
}

// toEnqueueLocked 返回「未下载窗口数 < lookAhead」时需补入队的窗口序号（升序）。
func (t *lookAheadTracker) toEnqueueLocked() []int {
	target := t.readWatermark + t.lookAhead
	var out []int
	for idx := t.readWatermark + 1; idx <= target && idx < t.totalWindows; idx++ {
		if _, running := t.inflightIdx[idx]; running {
			continue
		}
		out = append(out, idx)
	}
	return out
}

// setTotalWindows 设置文件窗口总数（planFor 后）。
func (t *lookAheadTracker) setTotalWindows(n int) {
	t.mu.Lock()
	t.totalWindows = n
	t.mu.Unlock()
}
