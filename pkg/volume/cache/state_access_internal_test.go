// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

// state_access_internal_test.go 锁定 P1-6：`accessAt` 从主快照分离后，**纯读命中不再触发
// 主快照重写**；access 侧文件独立落盘，重启后恢复。
//
// 目标语义（审查量化口径）：
//   - 纯读（仅 UpdateAccess）N 次后主快照 FlushCount 不增加；
//   - access 侧文件被写入；
//   - 重启后 accessAt 恢复（丢失也只影响 LRU 精度，不影响条目有效性）。

import (
	"os"
	"path/filepath"
	"testing"
)

// TestStore_PureAccessDoesNotRewriteMainSnapshot 锁定纯读不重写主快照。
func TestStore_PureAccessDoesNotRewriteMainSnapshot(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	s := openStoreForTest(t, path)
	ref := EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	if err := s.Put(Entry{Owner: "o", Volume: "v", Path: "o/user/a", Size: 4,
		State: StateClean, Storage: 0, AccessAt: 100}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	flushStoreForTest(t, s)
	mainFlushes := s.FlushCount()
	accessFlushes := s.AccessFlushCount()

	for i := range 100 {
		s.UpdateAccess(ref, int64(101+i))
	}
	flushStoreForTest(t, s)
	flushStoreForTest(t, s) // 第二次（无变更）也必须是空操作

	if got := s.FlushCount(); got != mainFlushes {
		t.Fatalf("纯读命中不得重写主快照：FlushCount %d → %d", mainFlushes, got)
	}
	if got := s.AccessFlushCount(); got <= accessFlushes {
		t.Fatalf("access 侧文件应被写入：AccessFlushCount=%d（之前 %d）", got, accessFlushes)
	}
	if _, err := os.Stat(filepath.Join(dir, "state.access.json")); err != nil {
		t.Fatalf("access 侧文件缺失: %v", err)
	}
	// 重启后 accessAt 恢复（来自侧文件，而非主快照）。
	got, ok := openStoreForTest(t, path).Get(ref)
	if !ok || got.AccessAt != 200 {
		t.Fatalf("重启后 accessAt = %d ok=%v, want 200", got.AccessAt, ok)
	}
}

// TestStore_AccessFileLostOnlyAffectsLRU 锁定 access 丢失只影响 LRU 精度：主快照条目仍在。
func TestStore_AccessFileLostOnlyAffectsLRU(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	s := openStoreForTest(t, path)
	ref := EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	if err := s.Put(Entry{Owner: "o", Volume: "v", Path: "o/user/a", Size: 4,
		State: StateClean, Storage: 0, AccessAt: 500}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	flushStoreForTest(t, s)
	if err := os.Remove(filepath.Join(dir, "state.access.json")); err != nil {
		t.Fatalf("移除 access 侧文件: %v", err)
	}
	s2 := openStoreForTest(t, path)
	got, ok := s2.Get(ref)
	if !ok || got.Size != 4 || got.State != StateClean {
		t.Fatalf("access 丢失后条目必须仍在：%+v ok=%v", got, ok)
	}
	if got.AccessAt != 0 {
		t.Fatalf("access 丢失后 accessAt 归零（LRU 精度损失，可接受）：%d", got.AccessAt)
	}
}
