// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package slo

// registry.go 是**多个 SLO 的集合**（服务端同时可能有 http_availability、upload_success
// 等多个 SLO）。
//
// ## 为什么需要 Registry 而不是单个 budget
//
// 真实的 SLO 不止一条：可用性、上传成功率、下载成功率各有目标。它们共享同一个中间件钩子
// （`Observe(请求结果)`），但**分桶各自独立**——一条 SLO 的窗口不该被另一条改。
// Registry 就是这个"一次观测、分发到各自预算"的落点，也让装配层只注入一个对象。
//
// ## 空集合的语义
//
// `Registry` 为 nil 或没有 SLO 时，`Observe` 是**空操作**（零分配、无锁）——
// 配置里没写 `slo.objectives` 时不得给请求热路径增加任何成本。

import (
	"sort"
	"time"
)

// Registry 持有若干 SLO 预算。
type Registry struct {
	budgets []*budget
	// byName 是 name → 预算（保证 name 唯一；重复定义在构造期拒绝）。
	byName map[string]*budget
}

// NewRegistry 按策略列表构造。任一策略非法 ⇒ 返回 error（配置错误必须响亮拒绝）。
func NewRegistry(policies []Policy) (*Registry, error) {
	r := &Registry{byName: make(map[string]*budget, len(policies))}
	for _, p := range policies {
		np, err := p.normalize()
		if err != nil {
			return nil, err
		}
		if _, dup := r.byName[np.Name]; dup {
			return nil, errDuplicateName(np.Name)
		}
		b := newBudget(np)
		r.byName[np.Name] = b
		r.budgets = append(r.budgets, b)
	}
	// 稳定顺序：指标输出（golden）与告警文本都依赖它，不能随 map 迭代随机。
	sort.Slice(r.budgets, func(i, j int) bool { return r.budgets[i].policy.Name < r.budgets[j].policy.Name })
	return r, nil
}

// errDuplicateName 构造重复 name 的错误（单独提出便于测试断言文案稳定）。
func errDuplicateName(name string) error {
	return &dupNameError{name: name}
}

type dupNameError struct{ name string }

func (e *dupNameError) Error() string {
	return "slo: name " + e.name + " 重复定义（每条 SLO 必须唯一）"
}

// Len 返回 SLO 数量（0 表示未启用）。
func (r *Registry) Len() int {
	if r == nil {
		return 0
	}
	return len(r.budgets)
}

// Observe 把一次请求结果分发给所有 SLO。nil / 空 Registry ⇒ 空操作。
//
// 注意：**所有 SLO 看到的是同一次观测**（同一个 ok），因为它们是同一批请求的不同口径
// （可用性看全量、上传成功率只看上传端点）。按端点分流由调用方决定传什么 ok 值。
func (r *Registry) Observe(ok bool) {
	if r == nil {
		return
	}
	for _, b := range r.budgets {
		b.Observe(ok)
	}
}

// observeAt 是 Observe 的时钟注入版本（测试用）。
func (r *Registry) observeAt(t time.Time, ok bool) {
	if r == nil {
		return
	}
	for _, b := range r.budgets {
		b.observeAt(t, ok)
	}
}

// Snapshots 返回全部 SLO 的当前状态（顺序按 name 升序，便于 golden 断言）。
func (r *Registry) Snapshots() []Snapshot {
	return r.snapshotsAt(time.Now())
}

// snapshotsAt 是 Snapshots 的时钟注入版本（测试用）。
func (r *Registry) snapshotsAt(now time.Time) []Snapshot {
	if r == nil {
		return nil
	}
	out := make([]Snapshot, 0, len(r.budgets))
	for _, b := range r.budgets {
		out = append(out, b.snapshotAt(now))
	}
	return out
}

// SnapshotOf 返回单条 SLO 的状态（name 不存在 ⇒ ok=false）。
func (r *Registry) SnapshotOf(name string) (Snapshot, bool) {
	return r.snapshotOfAt(name, time.Now())
}

func (r *Registry) snapshotOfAt(name string, now time.Time) (Snapshot, bool) {
	if r == nil {
		return Snapshot{}, false
	}
	b, ok := r.byName[name]
	if !ok {
		return Snapshot{}, false
	}
	return b.snapshotAt(now), true
}
