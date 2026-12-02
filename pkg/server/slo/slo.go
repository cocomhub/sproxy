// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package slo

// slo.go 是**错误预算（error budget）**计算核心。
//
// ## 为什么需要它
//
// 本仓已有 Apdex 三档（`sproxy_apdex_*`）与 p99 直方图，但两者都回答「**现在好不好**」，
// 回答不了「**还剩多少可用的失败额度**」。SLO 运维的实际问题是后者：既然承诺 99.9%，
// 那么本 30 天窗口内已经烧掉多少？还剩多少？什么时候应该停止发布（freeze）？
//
// 没有预算，SLO 就只是一条事后复盘的指标曲线；有了预算，它才变成**发布前置条件**。
//
// ## 口径（必须明确，否则数字无意义）
//
//   - `Objective` 是**目标成功率**（0.999 = 99.9%），不是允许失败率；
//   - `Window` 是滚动窗口（如 30 天 = `720h`），不是自然月；
//   - 预算总量 = `(1 - Objective) × 窗口内请求数` ⇒ **随流量自适应**（没有流量就没有预算，
//     也不会因为流量低就「白攒」）；
//   - `Consumed` = 窗口内的失败数；
//   - `Remaining` = `max(0, 总量 - 已用)`（**不为负**：超额烧毁时不给"负预算"制造歧义）；
//   - `RemainingRatio` = `Remaining / 总量`（总量为 0 ⇒ 1.0，即「没有流量 ⇒ 预算未动」）；
//   - `BurnRate` = `实际失败率 / 允许失败率`。1.0 = 正好按预算速度燃烧；>1 是超额消耗。
//     这个定义与 SRE workbook 的 burn rate 一致，可直接对照告警阈值（如 14.4 用于 1h 窗口）。
//
// ## 为什么用对齐分桶（而不是存每条观测）
//
// 存单条观测无界增长；用两个累计计数器（窗口内/上一窗口）又会在窗口边界出现「台阶」——
// 预算突然翻倍或清零，告警跟着抖动。对齐分桶（ring of `Window/Steps` 大小的桶，按
// `unixNano/step` 定位）让过期数据**逐桶**失效：内存上界 O(Steps)、边界无台阶、
// 计算 O(Steps)。桶的时间归属由**时间戳**决定，不依赖调用频率。
//
// ## 已锁定的精度（测试钉住，**不是缺陷**）
//
// 有效窗口是 `(Window-step, Window]`（略窄于名义窗口），且每条观测在窗口内停留恰好
// Steps 个 step——即**逐桶阶梯式**推进，不会平滑滑动。取舍：换来 O(Steps) 内存与
// 窗口内永不跳变的预算曲线；代价是窗口边界精度为 `step`（30 天/720 桶 ⇒ 1 小时）。
// `TestBudget_PartialExpiryIsGradual` / `TestBudget_WindowAlignmentIsBucketGranular`
// 把这两个性质钉住，防后人误以为漏算而"修"成存全部观测。
//
// 并发：`Observe` 在请求热路径，用互斥锁保护 ring（`Steps` 通常 ≤ 720，持锁区间只是
// 一次索引 + 两次加法，与 `pkg/server/metrics` 的 `labeledCounters` 同一取舍——
// 那个用了互斥而非 atomic，因为需要读-改-写整个 map）。

import (
	"fmt"
	"sync"
	"time"
)

// 默认参数（`Policy` 零值时的兜底）。
const (
	// DefaultWindow 是默认滚动窗口（30 天，与 SRE workbook 的月度 SLO 一致）。
	DefaultWindow = 30 * 24 * time.Hour
	// DefaultSteps 是默认分桶数：30 天 / 720 = **1 小时/桶**，与 burn-rate 告警的
	// 常用最细窗口对齐。
	DefaultSteps = 720
	// MaxSteps 是分桶数上限（防御配置错误：`steps` 极大 ⇒ 内存与遍历成本失控）。
	MaxSteps = 10000
)

// Policy 是单个 SLO 的定义。
type Policy struct {
	// Name 是 SLO 标识（出现在指标标签与告警文本里，如 "http_availability"）。
	Name string
	// Objective 是目标成功率（0 < Objective < 1；0.999 = 99.9%）。
	Objective float64
	// Window 是滚动窗口（<=0 ⇒ DefaultWindow）。
	Window time.Duration
	// Steps 是分桶数（<=0 ⇒ min(DefaultSteps, Window/1m 的整数) ⇒ 至少 1）。
	Steps int
}

// normalize 归一零值并校验。返回 error 表示该 SLO 定义不可用（配置错误必须响亮拒绝，
// 不静默降级成「永不告警」——那正是 B4 修的那类缺陷）。
func (p Policy) normalize() (Policy, error) {
	if p.Name == "" {
		return p, fmt.Errorf("slo: name 必填")
	}
	if !(p.Objective > 0 && p.Objective < 1) {
		return p, fmt.Errorf("slo %q: objective=%v 非法（必须 0 < objective < 1，如 0.999）", p.Name, p.Objective)
	}
	if p.Window <= 0 {
		p.Window = DefaultWindow
	}
	if p.Steps <= 0 {
		// 桶粒度不细于 1 分钟（否则 30 天窗口要几十万个桶）。
		steps := int(p.Window / time.Minute)
		if steps <= 0 {
			steps = 1
		}
		if steps > DefaultSteps {
			steps = DefaultSteps
		}
		p.Steps = steps
	}
	if p.Steps > MaxSteps {
		return p, fmt.Errorf("slo %q: steps=%d 超过上限 %d", p.Name, p.Steps, MaxSteps)
	}
	return p, nil
}

// Snapshot 是一次计算结果（调用方拿它渲染指标 / 判定告警）。
type Snapshot struct {
	// Name / Objective / Window 回显定义，避免调用方自己再拼一次。
	Name      string
	Objective float64
	Window    time.Duration
	// Total 是窗口内观测总数；Bad 是其中失败数。
	Total int64
	Bad   int64
	// Budget 是窗口内允许的失败总量（(1-Objective) × Total，取整后至少 1——见 totalBudget）。
	Budget int64
	// Remaining 是剩余预算（>=0）。
	Remaining int64
	// RemainingRatio 是剩余比例（0..1；没有任何流量 ⇒ 1）。
	RemainingRatio float64
	// BurnRate 是「实际失败率 / 允许失败率」；无流量 ⇒ 0。
	BurnRate float64
}

// Exhausted 报告预算是否已耗尽（= 当前失败数已达到或超过允许失败数）。
func (s Snapshot) Exhausted() bool { return s.Remaining == 0 && s.Total > 0 }

// String 便于日志/告警文本。
func (s Snapshot) String() string {
	return fmt.Sprintf("%s: %.3f%% 目标, 窗口 %s, 实际失败 %d/%d（预算 %d，剩 %d = %.1f%%，burn %.2f）",
		s.Name, s.Objective*100, s.Window, s.Bad, s.Total, s.Budget, s.Remaining, s.RemainingRatio*100, s.BurnRate)
}

// budget 是单个 SLO 的滚动错误预算。
type budget struct {
	policy Policy
	// step 是每个桶的时间宽度（Window/Steps，至少 1ns 以避免除零）。
	step time.Duration

	mu    sync.Mutex
	slots []slot
}

// slot 是一个时间桶。epoch 记录它当前承载的时间片编号；
// 观测到来时若 epoch 变了，说明该桶里的数据已过期一整圈 ⇒ 清零复用。
type slot struct {
	epoch int64
	good  int64
	bad   int64
}

func newBudget(p Policy) *budget {
	step := p.Window / time.Duration(p.Steps)
	if step <= 0 {
		step = time.Nanosecond
	}
	return &budget{policy: p, step: step, slots: make([]slot, p.Steps)}
}

// epochOf 把时间戳映射到「桶周期编号」：同一个 step 内的观测同属一个 epoch。
func (b *budget) epochOf(t time.Time) int64 {
	return t.UnixNano() / int64(b.step)
}

// Observe 记录一次请求结果。ok=true 记成功，false 记失败。
//
// 热路径：一次取锁 + 一次取模 + 两次加法。持锁区间内不做任何 I/O 或分配。
func (b *budget) Observe(ok bool) {
	b.observeAt(time.Now(), ok)
}

// observeAt 是 Observe 的时钟注入版本（测试用；生产走 Observe）。
func (b *budget) observeAt(t time.Time, ok bool) {
	epoch := b.epochOf(t)
	idx := int(((epoch % int64(len(b.slots))) + int64(len(b.slots))) % int64(len(b.slots)))

	b.mu.Lock()
	s := &b.slots[idx]
	if s.epoch != epoch {
		// 该桶要么从未用过，要么承载的是「一圈之前」的过期数据 ⇒ 清零复用。
		// 这正是对齐分桶的收益：过期按桶失效，窗口边界无台阶。
		*s = slot{epoch: epoch}
	}
	if ok {
		s.good++
	} else {
		s.bad++
	}
	b.mu.Unlock()
}

// Snapshot 计算当前窗口的状态（now 由调用方给，便于测试注入）。
func (b *budget) snapshotAt(now time.Time) Snapshot {
	nowEpoch := b.epochOf(now)
	// 窗口覆盖的 epoch 数量 = Steps（每桶一个 step，Steps×step = Window）。
	minEpoch := nowEpoch - int64(len(b.slots)) + 1

	var total, bad int64
	b.mu.Lock()
	for i := range b.slots {
		s := &b.slots[i]
		if s.epoch < minEpoch || s.epoch > nowEpoch {
			continue // 过期（或极端时钟回退导致"未来"）⇒ 不计入
		}
		total += s.good + s.bad
		bad += s.bad
	}
	b.mu.Unlock()

	return buildSnapshot(b.policy, total, bad)
}

// buildSnapshot 是纯函数：把 (total,bad) 换算成 Snapshot（便于单测直接验证口径）。
func buildSnapshot(p Policy, total, bad int64) Snapshot {
	snap := Snapshot{
		Name:      p.Name,
		Objective: p.Objective,
		Window:    p.Window,
		Total:     total,
		Bad:       bad,
	}
	if total <= 0 {
		// 没有流量 ⇒ 预算未动（不是"耗尽"，也不是 0/0 的 NaN）。
		snap.RemainingRatio = 1
		return snap
	}
	allowed := 1 - p.Objective
	snap.Budget = totalBudget(allowed, total)
	snap.Remaining = snap.Budget - bad
	if snap.Remaining < 0 {
		snap.Remaining = 0
	}
	snap.RemainingRatio = float64(snap.Remaining) / float64(snap.Budget)
	if allowed > 0 {
		snap.BurnRate = (float64(bad) / float64(total)) / allowed
	}
	return snap
}

// totalBudget 返回窗口内允许的失败总数。
//
// 取整语义：`(1-Objective) × total` 向上取整并**至少为 1**——
// 否则小流量窗口会算出 0 预算（如 99.9% × 100 请求 = 0.1 ⇒ 取整 0），使「1 次失败」
// 直接显示 100% 耗尽，与「允许 0.1 次失败」的直觉冲突。至少 1 让小额流量也有 1 次容错。
func totalBudget(allowed float64, total int64) int64 {
	n := int64(allowed*float64(total) + 0.999999)
	if n < 1 {
		n = 1
	}
	return n
}
