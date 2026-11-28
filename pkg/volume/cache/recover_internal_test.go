// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

// recover_internal_test.go 覆盖补传的**内部状态约束**（无法经公开 API 构造前置态）：
// `rebuilding` 期间拒绝补传（状态库正被整盘扫描改写），以及 transcribe 前的身份复核。

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

// openInternalRecoverPool 构造内部测试池（保留 store 句柄）。
func openInternalRecoverPool(t *testing.T) (*Pool, *Store) {
	t.Helper()
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "snapshot.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	p, err := Open(Config{
		Storages:      []Storage{{Index: 0, Root: filepath.Join(dir, "disk"), MaxBytes: 1 << 20}},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: 1 << 20,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p, store
}

// TestRecover_RejectedWhileRebuilding 重建进行中返回 ErrRebuilding（不得与整盘扫描并发改状态库）。
func TestRecover_RejectedWhileRebuilding(t *testing.T) {
	t.Parallel()
	p, _ := openInternalRecoverPool(t)
	mgr := NewRecoverManager(p, func(context.Context, EntryRef, string) error { return nil })
	p.rebuilding.Store(true)
	t.Cleanup(func() { p.rebuilding.Store(false) })
	if _, err := mgr.Recover(context.Background()); !errors.Is(err, ErrRebuilding) {
		t.Fatalf("重建中应返回 ErrRebuilding，got %v", err)
	}
}

// TestPromoteLocalOnly_RejectsConcurrentReplacement 并发覆盖写改变 LocalHash 时不得 promote
// （Minor-3：按 ref 重取并校验内容身份，绝不把别人的新内容标 clean）。
func TestPromoteLocalOnly_RejectsConcurrentReplacement(t *testing.T) {
	t.Parallel()
	p, store := openInternalRecoverPool(t)
	ref := EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	if err := store.Put(Entry{Owner: "o", Volume: "v", Path: "o/user/a", Size: 7, State: StateLocalOnly,
		Storage: 0, LocalHash: "new-hash"}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	ok, err := p.promoteLocalOnly(ref, "old-hash", 0)
	if err != nil || ok {
		t.Fatalf("hash 不一致时应拒绝 promote，got ok=%v err=%v", ok, err)
	}
	e, _ := store.Get(ref)
	if e.State != StateLocalOnly {
		t.Fatalf("条目应保持 local_only，got %q", e.State)
	}
}
