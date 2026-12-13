// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// quota_state_test.go 钉住 `quotaState`（Phase 5 / P5-B 的单一持有者）的三条契约：
//  1. staging 配额 Scope **挂独立根池**（不牵连 globalPool 的全局 usage）——M5 修复的不变式；
//  2. 同一 owner 的 staging Scope / tracker **必须复用同一实例**（tracker 含 sync.Cond，
//     每请求新建会让其它请求的 ReleaseUsage 广播唤不醒等待者）；
//  3. 未装配 globalPool 时返回 nil（零回归）。

import (
	"testing"

	"github.com/cocomhub/sproxy/pkg/quota"
)

// TestQuotaState_StagingScopeIsIndependentPool 锁定 staging 走**独立根池**：
// staging 的预留**不得**抬高 globalPool 的 usage（否则慢速外部卷上传会误拒无关 owner 的写）。
func TestQuotaState_StagingScopeIsIndependentPool(t *testing.T) {
	t.Parallel()
	global := quota.NewPool(1 << 20)
	var q quotaState

	sc := q.stagingScope(global, "alice", 1<<20, 1<<20)
	if sc == nil {
		t.Fatal("装配 globalPool 后 staging Scope 不应为 nil")
	}
	if _, err := sc.TryReserve(4096); err != nil {
		t.Fatalf("TryReserve: %v", err)
	}
	// **Usage 与 Reserved 都要为 0**：预留记在 Reserved（Commit 后才进 Usage），
	// 只查 Usage 会让"挂回全局池"的变异漏检（实测过一次）。
	if used, reserved := global.Usage(), global.Reserved(); used != 0 || reserved != 0 {
		t.Fatalf("staging 预留不得进入 globalPool 账本（M5 不变式）：usage=%d reserved=%d", used, reserved)
	}
	if q.stagingPool == nil {
		t.Fatal("应懒建独立 stagingPool")
	}
	// 预留记在 Reserved（未 Commit 前不计入 Usage）。
	if reserved := q.stagingPool.Reserved(); reserved != 4096 {
		t.Fatalf("staging 预留应计入 stagingPool.Reserved，got %d", reserved)
	}
}

// TestQuotaState_StagingReuseSameInstance 锁定复用：同 owner 两次取到**同一** Scope 与 tracker。
func TestQuotaState_StagingReuseSameInstance(t *testing.T) {
	t.Parallel()
	global := quota.NewPool(1 << 20)
	var q quotaState

	sc1 := q.stagingScope(global, "alice", 1<<20, 1<<20)
	sc2 := q.stagingScope(global, "alice", 1<<20, 1<<20)
	if sc1 != sc2 {
		t.Fatal("同 owner 的 staging Scope 必须复用同一实例")
	}
	tr1 := q.stagingTracker("alice", sc1)
	tr2 := q.stagingTracker("alice", sc2)
	if tr1 == nil || tr1 != tr2 {
		t.Fatal("同 owner 的 staging tracker 必须复用同一实例（含 cond，跨请求广播依赖它）")
	}
	// 不同 owner 各自独立。
	if other := q.stagingScope(global, "bob", 1<<20, 1<<20); other == sc1 {
		t.Fatal("不同 owner 不得共享 staging Scope")
	}
}

// TestQuotaState_NilWhenPoolUnassembled 锁定零回归：未装配 globalPool ⇒ nil（无配额能力）。
func TestQuotaState_NilWhenPoolUnassembled(t *testing.T) {
	t.Parallel()
	var q quotaState
	if sc := q.stagingScope(nil, "alice", 1<<20, 1<<20); sc != nil {
		t.Fatal("未装配 globalPool 时 staging Scope 必须为 nil")
	}
	if tr := q.stagingTracker("alice", nil); tr != nil {
		t.Fatal("scope 为 nil 时 tracker 必须为 nil")
	}
}
