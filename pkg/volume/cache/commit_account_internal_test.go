// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

// commit_account_internal_test.go 钉住 I4：`commitEntry` 必须**先写状态库、成功后再调整
// 记账**。旧实现先 `accounted += e.Size` 再 `store.Put`，Put 失败时账本已含该条目而状态库
// 没有 ⇒ 选盘水位被永久虚高占用，且 `accounted` 之和与状态库快照之和长期漂移。

import (
	"errors"
	"path/filepath"
	"testing"
)

// accountedTotal 返回本池各盘记账字节之和。
func accountedTotal(p *Pool) int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	var total int64
	for _, v := range p.accounted {
		total += v
	}
	return total
}

// snapshotTotal 返回状态库快照的条目字节之和（与记账同口径：负值归零）。
func snapshotTotal(p *Pool) int64 {
	var total int64
	for _, e := range p.store.Snapshot() {
		total += nonNegative(e.Size)
	}
	return total
}

// TestCommitEntry_PutFailureKeepsLedgerConsistent 注入状态库写失败：提交必须报错、
// 不产生记录，且记账不因失败条目漂移（含「已有同 ref 旧记录被替换」的场景）。
func TestCommitEntry_PutFailureKeepsLedgerConsistent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	p, perr := Open(Config{
		Storages:      []Storage{{Index: 0, Root: filepath.Join(dir, "disk"), MaxBytes: 1 << 20}},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: 1 << 20,
	})
	if perr != nil {
		t.Fatalf("Open: %v", perr)
	}
	t.Cleanup(func() { _ = p.Close() })
	prev := Entry{Owner: "o", Volume: "v", Path: "o/user/a", Size: 100, State: StateClean, Storage: 0}
	if cerr := p.Commit(prev); cerr != nil {
		t.Fatalf("Commit(prev): %v", cerr)
	}
	if got := accountedTotal(p); got != 100 {
		t.Fatalf("前置记账 = %d，期望 100", got)
	}

	boom := errors.New("注入状态库写失败")
	p.commitPutFn = func(Entry) error { return boom }
	next := prev
	next.Size = 300
	if cerr := p.Commit(next); !errors.Is(cerr, boom) {
		t.Fatalf("提交应返回注入错误：%v", cerr)
	}
	if got, want := accountedTotal(p), int64(100); got != want {
		t.Fatalf("Put 失败后记账 = %d，期望保持 %d（不得把失败条目录入账）", got, want)
	}
	if got, want := snapshotTotal(p), int64(100); got != want {
		t.Fatalf("Put 失败后快照字节 = %d，期望 %d", got, want)
	}
	p.commitPutFn = nil

	// 新条目同样不得在失败时被记账。
	fresh := Entry{Owner: "o", Volume: "v", Path: "o/user/b", Size: 50, State: StateClean, Storage: 0}
	p.commitPutFn = func(Entry) error { return boom }
	if cerr := p.Commit(fresh); !errors.Is(cerr, boom) {
		t.Fatalf("新条目提交应返回注入错误：%v", cerr)
	}
	if got := accountedTotal(p); got != 100 {
		t.Fatalf("失败的新条目不得入账：accounted=%d", got)
	}
	if _, ok := p.Entry(fresh.Ref()); ok {
		t.Fatal("失败的新条目不得出现在状态库")
	}
	p.commitPutFn = nil

	// 恢复后提交成功，账本之和必须等于快照之和。
	if cerr := p.Commit(next); cerr != nil {
		t.Fatalf("恢复后 Commit: %v", cerr)
	}
	if a, s := accountedTotal(p), snapshotTotal(p); a != s {
		t.Fatalf("账本之和 %d != 状态库快照之和 %d", a, s)
	}
}

// TestWriteHandleCommitReservationReleasedOnPutFailure 锁定 WriteHandle.Commit 的预留释放
// 与 I4 交互：Put 失败时在途预留必须已释放（不得因失败把预留永久留在 pending/accounted）。
func TestWriteHandleCommitReservationReleasedOnPutFailure(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	p, perr := Open(Config{
		Storages:      []Storage{{Index: 0, Root: filepath.Join(dir, "disk"), MaxBytes: 1 << 20}},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: 1 << 20,
	})
	if perr != nil {
		t.Fatalf("Open: %v", perr)
	}
	t.Cleanup(func() { _ = p.Close() })

	boom := errors.New("注入状态库写失败")
	p.commitPutFn = func(Entry) error { return boom }
	ref := EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	h, berr := p.BeginWrite(ref, 5)
	if berr != nil {
		t.Fatalf("BeginWrite: %v", berr)
	}
	if _, werr := h.Write([]byte("abcde")); werr != nil {
		t.Fatalf("Write: %v", werr)
	}
	if cerr := h.Commit(5, StateClean); !errors.Is(cerr, boom) {
		t.Fatalf("Commit 应返回注入错误：%v", cerr)
	}
	if got := accountedTotal(p); got != 0 {
		t.Fatalf("提交失败后记账 = %d，期望 0（预留已释放且未入账）", got)
	}
	if _, ok := p.Entry(ref); ok {
		t.Fatal("提交失败不得留下记录")
	}
	p.commitPutFn = nil
	h.Abort() // Commit 已转正物理文件后失败：Abort 幂等，只兜底释放
}
