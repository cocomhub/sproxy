// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package alerts

// alerts_slo_test.go 覆盖 SLO 错误预算告警（`slo_error_budget` source）。
//
// 与 alerts_poll_test.go 的分工：那里测磁盘/配额水位轮询，这里测 burn rate 判定。
//
// 断言重点：
//  1. 超阈值 ⇒ fire（含 burn_rate 与剩余预算的文本）；
//  2. 回到阈值下 ⇒ recover（恢复通知）；
//  3. **多阈值是独立告警**（key 带阈值）——一个高阈值 firing 不得让低阈值收不到通知；
//  4. 未注入 reader / 无规则 ⇒ 空操作（不 panic、不发通知）；
//  5. 阈值 <= 0 的规则被跳过（配置侧已拒绝，这里是引擎侧的防御）。

import (
	"context"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/notify"
)

// newSLOTestEngine 构造只装了 SLO 一条规则的引擎（阈值 threshold）。
func newSLOTestEngine(t *testing.T, threshold int, ch notify.Notifier) *Engine {
	t.Helper()
	eng := NewEngine(config.AlertConfig{
		Enabled: true,
		Rules: []config.AlertRule{{
			Source:    config.SourceSLOErrorBudget,
			Threshold: threshold,
			Channels:  []string{ch.Name()},
		}},
	}, testLogger())
	eng.Register(ch)
	t.Cleanup(eng.Close)
	return eng
}

// TestEngine_SLOBudgetFiresOverThreshold 超过阈值 ⇒ 告警文本含 burn rate 与剩余预算。
func TestEngine_SLOBudgetFiresOverThreshold(t *testing.T) {
	t.Parallel()
	ch := newMessageRecorder("wecom")
	eng := newSLOTestEngine(t, 5, ch)
	eng.SetSLOReader(func() []BudgetSnapshot {
		return []BudgetSnapshot{{Name: "http", BurnRate: 14.4, RemainingRatio: 0.3}}
	})

	eng.checkSLOBudgets(context.Background())
	msg := ch.recv(t)
	for _, want := range []string{"http", "14.40", "5", "30.0%"} {
		if !strings.Contains(msg.Text, want) {
			t.Errorf("告警文本缺 %q：%s", want, msg.Text)
		}
	}
	if msg.Object != "http" {
		t.Errorf("Object 应为 SLO 名，got %q", msg.Object)
	}
}

// TestEngine_SLOBudgetRecoversUnderThreshold 回到阈值下 ⇒ 恢复通知。
func TestEngine_SLOBudgetRecoversUnderThreshold(t *testing.T) {
	t.Parallel()
	ch := newMessageRecorder("wecom")
	eng := newSLOTestEngine(t, 5, ch)
	burn := 14.4
	eng.SetSLOReader(func() []BudgetSnapshot {
		return []BudgetSnapshot{{Name: "http", BurnRate: burn, RemainingRatio: 0.9}}
	})

	eng.checkSLOBudgets(context.Background())
	_ = ch.recv(t) // 先 firing

	burn = 0.5
	eng.checkSLOBudgets(context.Background())
	msg := ch.recv(t)
	if !strings.Contains(msg.Text, "回到阈值内") {
		t.Fatalf("应发恢复通知，got %s", msg.Text)
	}
}

// TestEngine_SLOBudgetDebounces 同状态重复检查只发一次（状态机去抖）。
func TestEngine_SLOBudgetDebounces(t *testing.T) {
	t.Parallel()
	ch := newMessageRecorder("wecom")
	eng := newSLOTestEngine(t, 5, ch)
	eng.SetSLOReader(func() []BudgetSnapshot {
		return []BudgetSnapshot{{Name: "http", BurnRate: 10, RemainingRatio: 0.5}}
	})

	eng.checkSLOBudgets(context.Background())
	_ = ch.recv(t)
	eng.checkSLOBudgets(context.Background())
	eng.checkSLOBudgets(context.Background())
	ch.expectSilent(t)
}

// TestEngine_SLOBudgetMultiThresholdIndependent **多阈值独立告警**：同一 SLO 配两条规则
// （5 与 14），burn=10 ⇒ 只有 5 那条 fire；burn=20 ⇒ 两条都 fire（各自的 key）。
//
// 这条用例锁住 key 必须带阈值：若 key 只带 SLO 名，5 先 firing 后 14 永远进不了 firing 状态。
func TestEngine_SLOBudgetMultiThresholdIndependent(t *testing.T) {
	t.Parallel()
	ch := newMessageRecorder("wecom")
	eng := NewEngine(config.AlertConfig{
		Enabled: true,
		Rules: []config.AlertRule{
			{Source: config.SourceSLOErrorBudget, Threshold: 5, Channels: []string{"wecom"}},
			{Source: config.SourceSLOErrorBudget, Threshold: 14, Channels: []string{"wecom"}},
		},
	}, testLogger())
	eng.Register(ch)
	t.Cleanup(eng.Close)

	burn := 10.0
	eng.SetSLOReader(func() []BudgetSnapshot {
		return []BudgetSnapshot{{Name: "http", BurnRate: burn, RemainingRatio: 0.5}}
	})

	// burn=10：只应触发阈值 5（14 未达）。
	eng.checkSLOBudgets(context.Background())
	first := ch.recv(t)
	if !strings.Contains(first.Text, "阈值 5") {
		t.Fatalf("先应触发阈值 5，got %s", first.Text)
	}
	ch.expectSilent(t)

	// burn=20：阈值 14 也应触发（独立 key ⇒ 独立状态）。
	burn = 20
	eng.checkSLOBudgets(context.Background())
	second := ch.recv(t)
	if !strings.Contains(second.Text, "阈值 14") {
		t.Fatalf("burn=20 应触发阈值 14，got %s（key 若只带 SLO 名，这里会收不到）", second.Text)
	}
}

// TestEngine_SLOBudgetNoReaderNoOp 未注入 reader ⇒ 空操作（不 panic、不告警）。
func TestEngine_SLOBudgetNoReaderNoOp(t *testing.T) {
	t.Parallel()
	ch := newMessageRecorder("wecom")
	eng := newSLOTestEngine(t, 5, ch)
	eng.checkSLOBudgets(context.Background())
	ch.expectSilent(t)
}

// TestEngine_SLOBudgetNoRulesNoOp 无 slo_error_budget 规则 ⇒ 即使有 reader 也不告警。
func TestEngine_SLOBudgetNoRulesNoOp(t *testing.T) {
	t.Parallel()
	ch := newMessageRecorder("wecom")
	eng := NewEngine(config.AlertConfig{
		Enabled: true,
		Rules:   []config.AlertRule{{Source: config.SourceDiskWatermark, Threshold: 90, Channels: []string{"wecom"}}},
	}, testLogger())
	eng.Register(ch)
	t.Cleanup(eng.Close)
	eng.SetSLOReader(func() []BudgetSnapshot {
		return []BudgetSnapshot{{Name: "http", BurnRate: 99}}
	})
	eng.checkSLOBudgets(context.Background())
	ch.expectSilent(t)
}

// TestEngine_SLOBudgetZeroThresholdSkipped 阈值 <= 0 的规则被引擎跳过
// （配置侧已拒绝，这里是防御；threshold=0 会让 `burnRate >= 0` 恒真 ⇒ 永不停歇的告警）。
func TestEngine_SLOBudgetZeroThresholdSkipped(t *testing.T) {
	t.Parallel()
	ch := newMessageRecorder("wecom")
	eng := NewEngine(config.AlertConfig{
		Enabled: true,
		Rules:   []config.AlertRule{{Source: config.SourceSLOErrorBudget, Threshold: 0, Channels: []string{"wecom"}}},
	}, testLogger())
	eng.Register(ch)
	t.Cleanup(eng.Close)
	eng.SetSLOReader(func() []BudgetSnapshot {
		return []BudgetSnapshot{{Name: "http", BurnRate: 5}}
	})
	eng.checkSLOBudgets(context.Background())
	ch.expectSilent(t)
}

// TestEngine_SLOBudgetMultipleSLOs 多个 SLO 各自独立判定（不同 key）。
func TestEngine_SLOBudgetMultipleSLOs(t *testing.T) {
	t.Parallel()
	ch := newMessageRecorder("wecom")
	eng := newSLOTestEngine(t, 5, ch)
	eng.SetSLOReader(func() []BudgetSnapshot {
		return []BudgetSnapshot{
			{Name: "http", BurnRate: 10, RemainingRatio: 0.5},
			{Name: "upload", BurnRate: 1, RemainingRatio: 0.9},
		}
	})
	eng.checkSLOBudgets(context.Background())
	msg := ch.recv(t)
	if msg.Object != "http" {
		t.Fatalf("只有 http 超阈值，got %q", msg.Object)
	}
	ch.expectSilent(t) // upload 不应告警
}
