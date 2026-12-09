// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package histogram 提供**无锁累积桶直方图**（Prometheus `le` 语义：第 i 个桶统计
// `v <= bounds[i]` 的**全部**样本，最后一个桶是 +Inf）。
//
// 为什么单独成包（2026-12-09 收敛）：这套桶数学此前在 `pkg/server/metrics`
// （`durationHistogram`）与 `pkg/volume/cache`（`latencyHistogram`）各有一份，
// 后者的注释写着「与 pkg/server/metrics 的同名实现同构，刻意不互相 import：能力包
// 不得反向依赖服务端作用域（R6）」—— 结论对（不能 import），但**手段错**：
// 正确做法是把通用能力**上移到两者都能依赖的层**，而不是复制实现。
// 桶语义（边界归首桶、累计不变量、+Inf 不丢计）是最容易写歪的地方，必须只有一份。
package histogram

import (
	"sort"
	"sync/atomic"
)

// Buckets 是无锁累积桶直方图。零值不可用（须经 New），但 **nil 接收者安全**
// （调用方普遍用「未装配 ⇒ nil 直方图」表达关闭）。
type Buckets struct {
	bounds []int64
	counts []atomic.Int64
	sum    atomic.Int64
	count  atomic.Int64
}

// New 返回边界为 bounds 的直方图；桶数 = len(bounds)+1（末桶为 +Inf）。
//
// bounds 会被**拷贝**：调用方常用包级变量提供边界，共享底层数组会让一次意外写入
// 静默改变所有实例的桶定义。
func New(bounds []int64) *Buckets {
	b := append([]int64(nil), bounds...)
	return &Buckets{bounds: b, counts: make([]atomic.Int64, len(b)+1)}
}

// Observe 记录一次观测值（v 的单位由调用方约定，通常是纳秒）。
func (h *Buckets) Observe(v int64) {
	if h == nil || len(h.counts) == 0 {
		return
	}
	i := sort.Search(len(h.bounds), func(i int) bool { return v <= h.bounds[i] })
	// Prometheus 直方图语义：`le` 桶为**累计**计数（<= le 的全部样本）。
	for j := i; j < len(h.counts); j++ {
		h.counts[j].Add(1)
	}
	h.sum.Add(v)
	h.count.Add(1)
}

// Snapshot 复制桶计数，并返回累计和与样本数（快照后与并发 Observe 无关）。
func (h *Buckets) Snapshot() (counts []int64, sum, count int64) {
	if h == nil || len(h.counts) == 0 {
		return nil, 0, 0
	}
	out := make([]int64, len(h.counts))
	for i := range h.counts {
		out[i] = h.counts[i].Load()
	}
	return out, h.sum.Load(), h.count.Load()
}

// Bounds 返回边界副本（渲染 `le` 标签用）。
func (h *Buckets) Bounds() []int64 {
	if h == nil {
		return nil
	}
	return append([]int64(nil), h.bounds...)
}

// Count 返回样本数（nil ⇒ 0）。
func (h *Buckets) Count() int64 {
	if h == nil {
		return 0
	}
	return h.count.Load()
}
