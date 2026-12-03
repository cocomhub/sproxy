// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

// state_minor_internal_test.go 钉住审查 Minor：自愈删除必须比较完整记录（不得删掉并发
// 新记录）、salvage 在锁内重取复核、AbortStaging 早退也清 pending。

import (
	"context"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestForget_KeepsConcurrentlyReplacedRecord 锁定 Important-4 的兄弟修复：自愈的
// 「观察 → 删除」必须比较完整记录（MTime/AccessAt），记录在观察后被并发替换时不得删除。
func TestForget_KeepsConcurrentlyReplacedRecord(t *testing.T) {
	t.Parallel()
	p, store, _, _ := newInternalRebuildPool(t, "v")
	ref := EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	writeInternalClean(t, p, ref, "data")
	seen, ok := store.Get(ref)
	if !ok {
		t.Fatal("前置：条目必须存在")
	}
	// 模拟并发 re-commit：同状态/大小/盘，仅 MTime/AccessAt 前进（新记录）。
	fresh := seen
	fresh.MTime++
	fresh.AccessAt++
	if err := store.Put(fresh); err != nil {
		t.Fatalf("Put(fresh): %v", err)
	}
	p.forget(ref, seen)
	if _, still := store.Get(ref); !still {
		t.Fatal("记录已被并发替换时不得自愈删除（否则会删掉新记录）")
	}
	// 记录未变时才删除。
	cur, ok := store.Get(ref)
	if !ok {
		t.Fatal("前置：记录仍在")
	}
	p.forget(ref, cur)
	if _, still := store.Get(ref); still {
		t.Fatal("记录未变时必须自愈删除")
	}
}

// TestSalvageLocked_RechecksCandidateUnderLock 锁定 Minor：Lstat 在锁外完成后，锁内必须按
// ref 重取并复核「仍是可转候选」；探测期间被并发升 clean 的记录不得被改写成 awaiting_upload。
func TestSalvageLocked_RechecksCandidateUnderLock(t *testing.T) {
	t.Parallel()
	p, store, _, _ := newInternalRebuildPool(t, "v")
	ref := EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	writeInternalClean(t, p, ref, "data")
	seen, ok := store.Get(ref)
	if !ok {
		t.Fatal("前置：条目必须存在")
	}
	// 探测快照仍是候选，但探测之后被并发升 clean（LastVerifyAt 已刷新）。
	seen.State = StateUnverified
	seen.Rebuilt = true
	seen.LastVerifyAt = 0
	if err := store.Put(seen); err != nil {
		t.Fatalf("Put(unverified): %v", err)
	}
	promoted := seen
	promoted.State = StateClean
	promoted.LastVerifyAt = 123
	if err := store.Put(promoted); err != nil {
		t.Fatalf("Put(promoted): %v", err)
	}

	p.mu.Lock()
	st := p.salvageLocked(seen)
	p.mu.Unlock()
	if st != salvageFailed {
		t.Fatalf("salvageLocked = %v, want salvageFailed（被并发改写后不得改动）", st)
	}
	cur, ok := store.Get(ref)
	if !ok || cur.State != StateClean || cur.LastVerifyAt != 123 {
		t.Fatalf("并发升 clean 的记录必须保持原状：%+v ok=%v", cur, ok)
	}
}

// TestAbortStaging_EarlyReturnForgetsPending 锁定 Minor：AbortStaging 在 ref 非法等早退路径
// 也必须清掉 pending（否则该路径的分配记录永久残留）。
func TestAbortStaging_EarlyReturnForgetsPending(t *testing.T) {
	t.Parallel()
	p, _, _, _ := newInternalRebuildPool(t, "v")
	sp := newStagingProvider(p, nil, EntryContext{})
	ctx := context.Background()
	ref := syncpkg.StagingRef{Volume: "v", Path: "o/user/a"}
	staged, err := sp.StagingPath(ctx, ref)
	if err != nil {
		t.Fatalf("StagingPath: %v", err)
	}
	if _, ok := sp.allocation(staged); !ok {
		t.Fatal("前置：分配必须已登记")
	}
	// 非法 ref（缺 volume）⇒ 早退；pending 必须被清理。
	if aerr := sp.AbortStaging(ctx, syncpkg.StagingRef{Path: "o/user/a"}, staged); aerr == nil {
		t.Fatal("非法 ref 必须报错")
	}
	if _, ok := sp.allocation(staged); ok {
		t.Fatal("早退路径必须清掉 pending 记录（Minor）")
	}
	if aerr := sp.AbortStaging(ctx, ref, staged); aerr != nil {
		t.Fatalf("正常 Abort 仍应成功（幂等）：%v", aerr)
	}
}
