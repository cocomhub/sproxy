// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package slo

// slo_test.go 覆盖错误预算的口径（这是最容易算错、且错了没人发现的部分）。
//
// 断言重点：
//  1. 预算 = (1-Objective) × Total（含**至少 1** 的取整语义）；
//  2. Remaining 不为负（超额烧毁时钳到 0）；
//  3. 无流量 ⇒ RemainingRatio=1、BurnRate=0（不是 NaN、也不显示"耗尽"）；
//  4. BurnRate 的定义（实际失败率 / 允许失败率）：1.0 = 正好按预算速度；
//  5. 滚动窗口的**逐桶过期**（无台阶）；
//  6. 非法 Policy 必须报错（不静默降级）。
//
// 时钟注入：全部用 observeAt/snapshotsAt 显式给时间，不用真实等待。

import (
	"strings"
	"testing"
	"time"
)

// fixedNow 是测试基准时间（1970 起点太远，用真实量级避免 int64 溢出误解）。
var fixedNow = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

func mustPolicy(t *testing.T, p Policy) Policy {
	t.Helper()
	np, err := p.normalize()
	if err != nil {
		t.Fatalf("policy 归一失败: %v", err)
	}
	return np
}

// TestBuildSnapshot_BudgetArithmetic 预算算术（纯函数，覆盖口径全部边界）。
func TestBuildSnapshot_BudgetArithmetic(t *testing.T) {
	t.Parallel()
	p := mustPolicy(t, Policy{Name: "http", Objective: 0.999, Window: 30 * 24 * time.Hour, Steps: 720})
	tests := []struct {
		name                  string
		total, bad            int64
		wantBudget            int64
		wantRemaining         int64
		wantRatio             float64
		wantBurn              float64
		wantExhaustedOnBadPos bool
	}{
		// 100k 请求、999 目标 ⇒ 允许 100 次失败。
		{name: "全成功", total: 100_000, bad: 0, wantBudget: 100, wantRemaining: 100, wantRatio: 1, wantBurn: 0},
		{name: "恰好在预算内", total: 100_000, bad: 99, wantBudget: 100, wantRemaining: 1, wantRatio: 0.01, wantBurn: 0.99},
		{name: "恰好用尽", total: 100_000, bad: 100, wantBudget: 100, wantRemaining: 0, wantRatio: 0, wantBurn: 1},
		{name: "超额烧毁（钳到 0，不为负）", total: 100_000, bad: 250, wantBudget: 100, wantRemaining: 0, wantRatio: 0, wantBurn: 2.5},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := buildSnapshot(p, tc.total, tc.bad)
			if s.Budget != tc.wantBudget {
				t.Errorf("Budget = %d，期望 %d（(1-0.999)×%d）", s.Budget, tc.wantBudget, tc.total)
			}
			if s.Remaining != tc.wantRemaining {
				t.Errorf("Remaining = %d，期望 %d", s.Remaining, tc.wantRemaining)
			}
			if diff := s.RemainingRatio - tc.wantRatio; diff > 1e-9 || diff < -1e-9 {
				t.Errorf("RemainingRatio = %v，期望 %v", s.RemainingRatio, tc.wantRatio)
			}
			if diff := s.BurnRate - tc.wantBurn; diff > 1e-9 || diff < -1e-9 {
				t.Errorf("BurnRate = %v，期望 %v（定义：实际失败率 / 允许失败率）", s.BurnRate, tc.wantBurn)
			}
			if s.Exhausted() != (tc.wantRemaining == 0 && tc.total > 0) {
				t.Errorf("Exhausted() = %v 与 Remaining 不一致", s.Exhausted())
			}
		})
	}
}

// TestBuildSnapshot_NoTraffic 无流量：不算 NaN、不显示耗尽、预算比例视为 1。
func TestBuildSnapshot_NoTraffic(t *testing.T) {
	t.Parallel()
	p := mustPolicy(t, Policy{Name: "http", Objective: 0.999, Steps: 60, Window: time.Hour})
	s := buildSnapshot(p, 0, 0)
	if s.Total != 0 || s.Bad != 0 {
		t.Fatalf("无流量时 Total/Bad 应为 0，got %d/%d", s.Total, s.Bad)
	}
	if s.RemainingRatio != 1 {
		t.Fatalf("无流量时 RemainingRatio 应为 1（预算未动），got %v", s.RemainingRatio)
	}
	if s.BurnRate != 0 {
		t.Fatalf("无流量时 BurnRate 应为 0（不得 NaN），got %v", s.BurnRate)
	}
	if s.Exhausted() {
		t.Fatal("无流量不得报告预算耗尽")
	}
}

// TestTotalBudget_AtLeastOne 小额流量也至少有 1 次容错。
//
// 反例（不许出现）：99.9% × 100 请求 = 0.1 次允许失败，取整成 0 ⇒ 1 次失败即「100% 耗尽」，
// 与「允许 0.1 次失败」的直觉冲突，也让预发布期的小流量测试永远红。
func TestTotalBudget_AtLeastOne(t *testing.T) {
	t.Parallel()
	tests := []struct {
		allowed float64
		total   int64
		want    int64
	}{
		{allowed: 0.001, total: 100, want: 1},  // 0.1 → 至少 1
		{allowed: 0.001, total: 999, want: 1},  // 0.999 → 向上取整 = 1
		{allowed: 0.001, total: 1000, want: 1}, // 恰好 1
		{allowed: 0.001, total: 1500, want: 2}, // 1.5 → 向上取整 2
		{allowed: 0.01, total: 100_000, want: 1000},
		{allowed: 0.5, total: 3, want: 2}, // 1.5 → 2
	}
	for _, tc := range tests {
		if got := totalBudget(tc.allowed, tc.total); got != tc.want {
			t.Errorf("totalBudget(%v, %d) = %d，期望 %d", tc.allowed, tc.total, got, tc.want)
		}
	}
}

// TestBudget_RollingWindowExpiry 滚动窗口：超出窗口的观测过期，且**逐桶**失效。
func TestBudget_RollingWindowExpiry(t *testing.T) {
	t.Parallel()
	// 1 小时窗口 / 4 桶 ⇒ 每桶 15 分钟。
	p := mustPolicy(t, Policy{Name: "http", Objective: 0.5, Window: time.Hour, Steps: 4})
	b := newBudget(p)

	// 全部记录在 now 之前 20 分钟（落在窗口内）。
	b.observeAt(fixedNow.Add(-20*time.Minute), true)
	b.observeAt(fixedNow.Add(-20*time.Minute), false)

	s := b.snapshotAt(fixedNow)
	if s.Total != 2 || s.Bad != 1 {
		t.Fatalf("窗口内应有 2 次观测（1 失败），got total=%d bad=%d", s.Total, s.Bad)
	}

	// 把时间推到 1 小时 5 分之后：原观测整体出窗 ⇒ 归零。
	s2 := b.snapshotAt(fixedNow.Add(65 * time.Minute))
	if s2.Total != 0 {
		t.Fatalf("超出窗口的观测应过期，got total=%d", s2.Total)
	}
	if s2.RemainingRatio != 1 {
		t.Fatalf("过期后应视为无流量（比例 1），got %v", s2.RemainingRatio)
	}
}

// TestBudget_PartialExpiryIsGradual 部分过期是**逐桶**的（无台阶）。
//
// 这是对齐分桶相对"两个累计计数器"的核心收益：窗口边界不会让预算突然翻倍/清零。
//
// 时间选择沿用分桶对齐的固有性质（见 slo.go 顶部说明）：当前桶 + 往前 Steps-1 个桶构成
// 窗口，所以只把观测放在**最近 3 个桶**里（4 桶窗口），再前进一个 step，应恰好丢掉最老
// 的一桶、而不是整体清零。
func TestBudget_PartialExpiryIsGradual(t *testing.T) {
	t.Parallel()
	// 1 小时 / 4 桶（15 分钟每桶）。
	p := mustPolicy(t, Policy{Name: "http", Objective: 0.5, Window: time.Hour, Steps: 4})
	b := newBudget(p)

	// 最近 3 个桶各记 10 次成功：now、-15m、-30m 恰好落在三个相邻桶。
	for _, off := range []time.Duration{0, -15 * time.Minute, -30 * time.Minute} {
		for range 10 {
			b.observeAt(fixedNow.Add(off), true)
		}
	}
	if got := b.snapshotAt(fixedNow).Total; got != 30 {
		t.Fatalf("窗口内应有 30 次观测，got %d", got)
	}

	// 逐桶出窗（每个观测在窗口内活 Steps 个 step）：
	//   +15m：新观测仍是“最老一个”，还没到退役期 ⇒ 仍 30（**这是分桶对齐的固有滞后**，
	//         不是漏算——它换来的是窗口内永远不跳变）。
	//   +30m / +45m / +60m：每次恰好掉一桶 ⇒ 20 / 10 / 0。
	for _, tc := range []struct {
		advance time.Duration
		want    int64
	}{
		{15 * time.Minute, 30},
		{30 * time.Minute, 20},
		{45 * time.Minute, 10},
		{60 * time.Minute, 0},
	} {
		if got := b.snapshotAt(fixedNow.Add(tc.advance)).Total; got != tc.want {
			t.Fatalf("前进 %v 后应为 %d 次（总量阶梯式下降，说明逐桶过期生效），got %d",
				tc.advance, tc.want, got)
		}
	}
}

// TestBudget_WindowAlignmentIsBucketGranular 锁定分桶对齐的**固有精度**：
// 有效窗口是 (Window-step, Window]——比窗口略早但落在已过期桶里的观测不计入。
//
// 这是设计选择（内存上界 O(Steps)、边界无台阶），不是缺陷；用测试钉住免得后人误以为
// 是漏算而"修"成存全部观测。
func TestBudget_WindowAlignmentIsBucketGranular(t *testing.T) {
	t.Parallel()
	// 1 小时 / 4 桶 ⇒ 每桶 15 分钟。
	p := mustPolicy(t, Policy{Name: "http", Objective: 0.5, Window: time.Hour, Steps: 4})
	b := newBudget(p)

	// -50m 落在「11:10」那个桶（以 12:00 为 now 时），该桶已出窗 ⇒ 不计入。
	b.observeAt(fixedNow.Add(-50*time.Minute), true)
	// -5m 落在当前窗口内 ⇒ 计入。
	b.observeAt(fixedNow.Add(-5*time.Minute), true)

	if got := b.snapshotAt(fixedNow).Total; got != 1 {
		t.Fatalf("应只计入窗口内的 1 次观测（-50m 的桶已出窗），got %d", got)
	}
}

// TestBudget_SameSlotReuseClearsStaleData 同槽位被新周期复用时必须清零（不残留上圈数据）。
func TestBudget_SameSlotReuseClearsStaleData(t *testing.T) {
	t.Parallel()
	p := mustPolicy(t, Policy{Name: "http", Objective: 0.999, Window: time.Hour, Steps: 2})
	b := newBudget(p)

	b.observeAt(fixedNow, false) // 落在某槽位
	b.observeAt(fixedNow.Add(time.Hour), true)
	// 一小时后，第一个观测早已出窗；同槽位被新周期复用 ⇒ 只剩 1 次成功。
	s := b.snapshotAt(fixedNow.Add(time.Hour))
	if s.Total != 1 || s.Bad != 0 {
		t.Fatalf("同槽位复用应清零旧数据，got total=%d bad=%d", s.Total, s.Bad)
	}
}

// TestPolicy_NormalizeRejectsInvalid 非法定义必须报错（不静默降级）。
func TestPolicy_NormalizeRejectsInvalid(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		p       Policy
		wantErr bool
	}{
		{name: "缺 name", p: Policy{Objective: 0.999}, wantErr: true},
		{name: "objective=0", p: Policy{Name: "a", Objective: 0}, wantErr: true},
		{name: "objective=1", p: Policy{Name: "a", Objective: 1}, wantErr: true},
		{name: "objective>1", p: Policy{Name: "a", Objective: 1.5}, wantErr: true},
		{name: "objective 负数", p: Policy{Name: "a", Objective: -0.1}, wantErr: true},
		{name: "steps 超上限", p: Policy{Name: "a", Objective: 0.9, Steps: MaxSteps + 1}, wantErr: true},
		{name: "合法（零值 window/steps 走默认）", p: Policy{Name: "a", Objective: 0.999}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := tc.p.normalize()
			if tc.wantErr && err == nil {
				t.Fatalf("应报错（配置错误必须响亮拒绝，不能静默降级成永不告警）")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("应通过，got %v", err)
			}
		})
	}
}

// TestPolicy_DefaultsApplied 零值归一：窗口 30 天、步长 1 小时（720 桶）。
func TestPolicy_DefaultsApplied(t *testing.T) {
	t.Parallel()
	np := mustPolicy(t, Policy{Name: "a", Objective: 0.999})
	if np.Window != DefaultWindow {
		t.Errorf("Window = %v，期望默认 %v", np.Window, DefaultWindow)
	}
	if np.Steps != DefaultSteps {
		t.Errorf("Steps = %d，期望默认 %d（30 天 / 1 小时）", np.Steps, DefaultSteps)
	}
}

// TestRegistry_ObserveFansOutToAll 一次观测分发给所有 SLO，且各 SLO 独立。
func TestRegistry_ObserveFansOutToAll(t *testing.T) {
	t.Parallel()
	r, err := NewRegistry([]Policy{
		{Name: "http", Objective: 0.5, Window: time.Hour, Steps: 60},
		{Name: "upload", Objective: 0.5, Window: time.Hour, Steps: 60},
	})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	if r.Len() != 2 {
		t.Fatalf("Len = %d，期望 2", r.Len())
	}
	r.observeAt(fixedNow, true)
	r.observeAt(fixedNow, false)

	snaps := r.snapshotsAt(fixedNow)
	if len(snaps) != 2 {
		t.Fatalf("应返回 2 条快照，got %d", len(snaps))
	}
	for _, s := range snaps {
		if s.Total != 2 || s.Bad != 1 {
			t.Errorf("%s: 应看到同一次观测（total=2 bad=1），got total=%d bad=%d", s.Name, s.Total, s.Bad)
		}
	}
}

// TestRegistry_SnapshotsSortedByName 快照顺序稳定（golden / 告警文本依赖）。
func TestRegistry_SnapshotsSortedByName(t *testing.T) {
	t.Parallel()
	r, err := NewRegistry([]Policy{
		{Name: "zebra", Objective: 0.9, Window: time.Hour, Steps: 60},
		{Name: "alpha", Objective: 0.9, Window: time.Hour, Steps: 60},
		{Name: "mike", Objective: 0.9, Window: time.Hour, Steps: 60},
	})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	snaps := r.snapshotsAt(fixedNow)
	got := make([]string, 0, len(snaps))
	for _, s := range snaps {
		got = append(got, s.Name)
	}
	want := []string{"alpha", "mike", "zebra"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("快照顺序 = %v，期望按 name 升序 %v", got, want)
		}
	}
}

// TestRegistry_DuplicateNameRejected 重名必须报错（否则同一 name 两条预算，指标语义混乱）。
func TestRegistry_DuplicateNameRejected(t *testing.T) {
	t.Parallel()
	_, err := NewRegistry([]Policy{
		{Name: "http", Objective: 0.99, Window: time.Hour, Steps: 60},
		{Name: "http", Objective: 0.9, Window: time.Hour, Steps: 60},
	})
	if err == nil {
		t.Fatal("重名应被拒绝")
	}
	if !strings.Contains(err.Error(), "重复定义") {
		t.Fatalf("错误文案应说明重复定义，got %v", err)
	}
}

// TestRegistry_NilIsNoOp nil Registry 全部方法是空操作（未配置 SLO ⇒ 请求热路径零成本）。
func TestRegistry_NilIsNoOp(t *testing.T) {
	t.Parallel()
	var r *Registry
	r.Observe(true) // 不得 panic
	r.observeAt(fixedNow, false)
	if r.Len() != 0 {
		t.Fatalf("nil Len 应为 0")
	}
	if snaps := r.Snapshots(); snaps != nil {
		t.Fatalf("nil Snapshots 应为 nil，got %v", snaps)
	}
	if _, ok := r.SnapshotOf("http"); ok {
		t.Fatal("nil SnapshotOf 应返回 ok=false")
	}
}

// TestRegistry_SnapshotOf 按 name 取单条（存在/不存在）。
func TestRegistry_SnapshotOf(t *testing.T) {
	t.Parallel()
	r, err := NewRegistry([]Policy{{Name: "http", Objective: 0.5, Window: time.Hour, Steps: 60}})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	if _, ok := r.SnapshotOf("http"); !ok {
		t.Fatal("已定义的 SLO 应可查询")
	}
	if _, ok := r.SnapshotOf("nope"); ok {
		t.Fatal("未定义的 SLO 应返回 ok=false")
	}
}

// TestSnapshot_String 格式化含关键口径（日志可读性）。
func TestSnapshot_String(t *testing.T) {
	t.Parallel()
	p := mustPolicy(t, Policy{Name: "http", Objective: 0.999, Window: 30 * 24 * time.Hour, Steps: 720})
	s := buildSnapshot(p, 100_000, 250)
	out := s.String()
	for _, want := range []string{"http", "99.900%", "250/100000", "burn 2.50"} {
		if !strings.Contains(out, want) {
			t.Errorf("String() 缺 %q：%s", want, out)
		}
	}
}
