// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package jobreg 是**进程内后台作业注册表**：按 key 惰性创建并复用作业对象，
// 同一 key **单飞**（并发请求共享同一作业实例，避免重复启动昂贵扫描）。
//
// 为什么独立成包（装配根瘦身 P2）：`jobFor` 此前是 `*Handlers` 的方法、状态存在
// `Handlers.auditJobs`（`map[string]any` + `sync.Mutex`）。它是**跨域共享状态容器** ——
// 孤儿审计（`orphansHandler`）与元数据审计（`metaAuditJobFor`）共用同一张表。
// 容器绑在装配根 ⇒ 两个域的 handler 都无法下放（本会话 `meta` 域因此回滚）。
//
// 抽成独立容器后：
//   - 生命周期归容器（进程内、随进程退出，无需 Close）；
//   - 域包经 `Deps` 拿 `*jobreg.Registry`，不再需要 `*Handlers`。
//
// 类型安全说明：`GetOrCreate` 返回 `any`，调用方用类型断言取回自己的作业类型
// （历史形态保留）。**不要**在容器里做类型检查 —— 容器不理解业务类型，
// 让断言留在调用点（断言失败会 panic，属编程错误，fail-fast）。
package jobreg

import "sync"

// Registry 是按 key 单飞的作业表。零值可用。
type Registry struct {
	mu   sync.Mutex
	jobs map[string]any
}

// New 构造注册表。
func New() *Registry { return &Registry{} }

// GetOrCreate 返回 key 对应的作业；不存在则用 mk 创建并登记。
//
// mk 在**持锁**状态下调用 ⇒ 必须轻量（只做构造，不做 IO/扫描）。
// 并发调用同一 key 时，只有一个 mk 会执行（其余复用其结果）。
func (r *Registry) GetOrCreate(key string, mk func() any) any {
	if r == nil {
		// nil 容器：仍然返回一个临时对象（调用方不会缓存），保证 nil 安全。
		return mk()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.jobs == nil {
		r.jobs = map[string]any{}
	}
	j, ok := r.jobs[key]
	if !ok {
		j = mk()
		r.jobs[key] = j
	}
	return j
}

// Get 只读查询 key 对应的作业（不存在返回 false）；不创建新作业。
//
// 用途：状态端点先判断「是否有进行中/已完成的作业」，而不是为了查询状态无所事事地
// 在注册表里留下一个空作业对象。
func (r *Registry) Get(key string) (any, bool) {
	if r == nil {
		return nil, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	j, ok := r.jobs[key]
	return j, ok
}

// Len 返回已登记的作业数（可观测/测试用）。
func (r *Registry) Len() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.jobs)
}
