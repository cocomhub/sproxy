// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package issues

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// TestRunDue_FairSchedulingByKind 锁定 2026-12-02 实测缺陷（按 kind 公平调度）：
//
// 现象：263 条 `blob_md5_unconverged` 里 5 条 attempts 恒 0、`last_seen` 停在 18:17，
// 而 `blob_pending_verify` 有 254 条各 90s 的慢项（单条重校验要等远端可见）。
// 根因：`RunDue` 串行遍历 `Due()`，按 `LastSeen` 降序 ⇒ 慢 kind 的旧条目把
// tick 时间吃满（254×90s ≈ 6h/tick），**其他 kind 被饿死**（永不被处理）。
//
// 修复语义：`Due` 之后按 kind **轮转**做初步公平交织，且 `RunDue` 支持**每 tick 预算**
// （超预算即返回，下个 tick 继续）——保证任何 kind 都不会被别的 kind 无限期饿死。
func TestRunDue_FairSchedulingByKind(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC)
	m := New(Options{Clock: func() time.Time { return now }})

	// 慢 kind：3 条（模拟 pending_verify，执行器要 90s）
	for i := range 3 {
		m.Report(Item{Kind: KindBlobPendingVerify, Volume: "slowvol", Path: fmt.Sprintf("slow/%d", i), Retryable: true})
	}
	// 快 kind：2 条（模拟 md5_unconverged）
	for i := range 2 {
		m.Report(Item{Kind: KindBlobMD5Unconverged, Volume: "fastvol", Path: fmt.Sprintf("fast/%d", i), Retryable: true})
	}
	later := now.Add(time.Hour)
	execs := map[Kind]RetryFunc{}
	var order []string
	for _, k := range []Kind{KindBlobPendingVerify, KindBlobMD5Unconverged} {
		kk := k
		execs[kk] = func(_ context.Context, it Item) error {
			order = append(order, string(kk)+"/"+it.Path)
			return nil
		}
	}
	_ = m.RunDue(context.Background(), later, execs)

	// 公平性：前 4 个执行里必须出现**两个 kind**（轮转交织），而不是先把慢 kind 跑完。
	if len(order) < 4 {
		t.Fatalf("应执行至少 4 条，实际 %d：%v", len(order), order)
	}
	if containsPrefix(order[0], string(KindBlobPendingVerify)) ==
		containsPrefix(order[1], string(KindBlobPendingVerify)) {
		t.Fatalf("前两条应来自不同 kind（轮转），实际：%v", order)
	}
}

// TestRunDue_TickBudgetStopsEarly 锁定「一个 tick 不能无限跑」（tick 预算）：
// 给定预算 1 条 ⇒ 只执行 1 条就返回（其余留给下个 tick），且未执行的仍在 open。
func TestRunDue_TickBudgetStopsEarly(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC)
	m := New(Options{Clock: func() time.Time { return now }, TickBudget: 1})
	for i := range 5 {
		m.Report(Item{Kind: KindBlobMD5Unconverged, Volume: "v", Path: fmt.Sprintf("f/%d", i), Retryable: true})
	}
	ran := 0
	execs := map[Kind]RetryFunc{KindBlobMD5Unconverged: func(context.Context, Item) error {
		ran++
		return nil
	}}
	_ = m.RunDue(context.Background(), now.Add(time.Hour), execs)
	if ran != 1 {
		t.Fatalf("预算 1 应只执行 1 条，实际 %d", ran)
	}
	if n := len(m.Due(context.Background(), now.Add(2*time.Hour))); n != 4 {
		t.Fatalf("剩余应 4 条（预算外留待下 tick），实际 %d", n)
	}
}

func containsPrefix(s, p string) bool {
	return len(s) >= len(p) && s[:len(p)] == p
}
