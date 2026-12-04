// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

// reachability.go —— 「源可达性」可选能力（淘汰优先级用）。
//
// 设计要点：
//   - **可选**：`SetReachabilityJudge` 未调用时 `reachable` 恒为 true ⇒ 淘汰行为与旧版一致；
//   - **不参与正确性**：判定结果只影响「先淘汰谁」，绝不影响读/写/命中语义；
//   - **调用点在淘汰候选收集**（每次淘汰每文件一次），不进热读路径；
//   - 判定方（装配层）负责缓存自己的解析结果，避免每轮重复解析。

// ReachabilityJudge 报告某条目当前是否「源仍可达」（能解析回逻辑对象）。
//
// 返回 false 的条目在淘汰时**优先于 LRU** 被清掉（它们不可读、纯占容量）。
// 实现方不得阻塞过久：它在淘汰候选收集阶段被逐文件调用。
type ReachabilityJudge func(ref EntryRef) bool

// SetReachabilityJudge 注入「源可达性」判定（nil = 全部可达）。
//
// 只应在池打开后、开始服务前调用一次；并发安全（与淘汰读取用同一把锁）。
func (p *Pool) SetReachabilityJudge(judge ReachabilityJudge) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.reachability = judge
	p.mu.Unlock()
}

// reachable 报告条目是否可达（未注入判定 ⇒ true）。
//
// 调用方须持有 p.mu（与 reachability 写入同锁），避免读到半更新的函数值。
func (p *Pool) reachable(ref EntryRef) bool {
	if p.reachability == nil {
		return true
	}
	return p.reachability(ref)
}
