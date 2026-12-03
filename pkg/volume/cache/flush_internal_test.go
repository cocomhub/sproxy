// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

// flush_internal_test.go 钉住 Important-2：Commit/失效默认只标脏，落盘由合并 worker 的 ticker
// 完成（同一 tick 内的多次变更合并为一次整库写），Close 仍做最终同步落盘。
//
// **awaiting_upload 例外**（P2-2，2026-11-28）：`StateAwaitingUpload` 提交在 `commitEntry` 内**同步落盘**
// ——它是远端写入失败后的唯一本地副本，崩溃窗口内丢记录会导致永不补传（见
// TestFlush_AwaitingUploadCommitIsSynchronouslyPersisted；边界由
// TestFlush_CleanCommitStaysDeferred 锁定）。

import (
	"path/filepath"
	"testing"
)

// TestFlush_CommitsAreMergedIntoOneSnapshot 锁定合并落盘：连续 N 次 Commit 不产生任何
// 写盘（FlushCount 不变），一次 round 把全部变更合成一份快照。
func TestFlush_CommitsAreMergedIntoOneSnapshot(t *testing.T) {
	t.Parallel()
	p, store, _, _ := newInternalRebuildPool(t, "v")
	p.StopFlusher() // 停掉与池同生命周期的后台 flusher，本用例自己驱动合并轮次（确定性观测）
	const entries = 20
	for i := range entries {
		e := Entry{Owner: "o", Volume: "v", Path: "o/user/f" + string(rune('a'+i)), Size: 1,
			State: StateClean, Storage: 0, AccessAt: 100}
		if err := p.Commit(e); err != nil {
			t.Fatalf("Commit(%d): %v", i, err)
		}
	}
	// 后台 flusher 与池同生命周期：这里只要求「Commit 本身不触发同步落盘」——
	// 用「此刻 FlushCount 是否由 Commit 推进」不可靠（后台 tick 可能已落盘），故改测
	// 脏标记（Commit 必须标脏交给合并落盘）与合并轮次的增量。
	if !store.Dirty() {
		t.Fatal("Commit 必须把状态库标脏（供 flusher 落盘）")
	}

	before := store.FlushCount()
	w := &flusherWorker{pool: p} // 独立驱动一轮，避免依赖后台 worker 的调度时刻
	w.round()
	if got := store.FlushCount(); got != before+1 {
		t.Fatalf("同周期 %d 次变更必须合并为 1 次落盘：FlushCount=%d→%d", entries, before, got)
	}
	if store.Dirty() {
		t.Fatal("落盘成功后不脏")
	}
	w.round()
	if got := store.FlushCount(); got != before+1 {
		t.Fatalf("无变更的轮次不得写盘：FlushCount=%d", got)
	}
	if got := store.Len(); got != entries {
		t.Fatalf("快照必须包含全部 %d 条变更（Len=%d）", entries, got)
	}
}

// TestFlush_AwaitingUploadCommitIsSynchronouslyPersisted 钉住 awaiting_upload 的**同步落盘**语义
// （2026-11-28 修复 P2-2）：awaiting_upload 是远端写入失败后的**唯一本地副本**，若只标脏等
// 30s 合并落盘，进程在窗口内崩溃 ⇒ 快照无该记录 ⇒ 重启重建把物理文件登记为
// unverified(Rebuilt) ⇒ 核对 salvage 成 awaiting_upload 但仍带 Rebuilt ⇒ 幽灵保护跳过 ⇒
// 唯一副本**永不补传**。因此 awaiting_upload 提交必须当场落盘（低频路径，热路径不受影响）。
func TestFlush_AwaitingUploadCommitIsSynchronouslyPersisted(t *testing.T) {
	t.Parallel()
	p, store, statePath, _ := newInternalRebuildPool(t, "v")
	p.StopFlusher() // 排除后台 tick 干扰：同步落盘必须是 Commit 自己做的
	e := Entry{Owner: "o", Volume: "v", Path: "o/user/lo", Size: 1,
		State: StateAwaitingUpload, Storage: 0, AccessAt: 100}
	before := store.FlushCount()
	if err := p.Commit(e); err != nil {
		t.Fatalf("Commit(awaiting_upload): %v", err)
	}
	if got := store.FlushCount(); got != before+1 {
		t.Fatalf("awaiting_upload 提交必须同步落盘一次：FlushCount=%d→%d", before, got)
	}
	if store.Dirty() {
		t.Fatal("同步落盘后不应仍有未落盘变更")
	}
	// 直接重开状态库必须能读到该条目（崩溃窗口内也不丢失唯一副本的补传依据）。
	reopened, err := OpenStore(statePath)
	if err != nil {
		t.Fatalf("OpenStore(reopen): %v", err)
	}
	rec, ok := reopened.Get(e.Ref())
	if !ok || rec.State != StateAwaitingUpload {
		t.Fatalf("重开状态库必须读到 awaiting_upload 记录：%+v ok=%v", rec, ok)
	}
}

// TestFlush_CleanCommitStaysDeferred 锁定同步落盘的**边界**：只有 awaiting_upload 同步写盘，
// 其余状态（clean 等热路径）仍只标脏、由合并 worker 落盘。
func TestFlush_CleanCommitStaysDeferred(t *testing.T) {
	t.Parallel()
	p, store, _, _ := newInternalRebuildPool(t, "v")
	p.StopFlusher()
	e := Entry{Owner: "o", Volume: "v", Path: "o/user/c", Size: 1,
		State: StateClean, Storage: 0, AccessAt: 100}
	if err := p.Commit(e); err != nil {
		t.Fatalf("Commit(clean): %v", err)
	}
	if got := store.FlushCount(); got != 0 {
		t.Fatalf("clean 提交不得同步落盘（仍走合并落盘）：FlushCount=%d", got)
	}
	if !store.Dirty() {
		t.Fatal("clean 提交必须标脏交给合并落盘")
	}
}

// TestFlush_ClosePersistsAllDeferredCommits 锁定收尾语义：进程退出点（Close）同步落盘，
// 重启后能把合并落盘期间未写盘的变更全部读回。
func TestFlush_ClosePersistsAllDeferredCommits(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	statePath := filepath.Join(base, "meta", "pool.json")
	store, err := OpenStore(statePath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	p, err := Open(Config{
		Storages:      []Storage{{Index: 0, Root: filepath.Join(base, "disk"), MaxBytes: 1 << 20}},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: 1 << 20,
		Volumes:       []string{"v"},
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	p.StopFlusher() // 关闭前不做后台落盘，确保「全部变更由 Close 收尾」可观测
	for i := range 3 {
		e := Entry{Owner: "o", Volume: "v", Path: "o/user/f" + string(rune('a'+i)), Size: 1,
			State: StateClean, Storage: 0, AccessAt: 100}
		if cerr := p.Commit(e); cerr != nil {
			t.Fatalf("Commit(%d): %v", i, cerr)
		}
	}
	if got := store.FlushCount(); got != 0 {
		t.Fatalf("关闭前不得有落盘（Commit 只标脏）：FlushCount=%d", got)
	}
	if cerr := p.Close(); cerr != nil {
		t.Fatalf("Close: %v", cerr)
	}
	reopened, err := OpenStore(statePath)
	if err != nil {
		t.Fatalf("OpenStore(reopen): %v", err)
	}
	if got := reopened.Len(); got != 3 {
		t.Fatalf("Close 后快照必须包含全部变更：Len=%d, want 3", got)
	}
}
