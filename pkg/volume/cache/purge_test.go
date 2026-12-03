// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

// purge_test.go 钉住运维清空的**原子语义**（任务 17 第 2 轮审查）：
// 统计、awaiting_upload 守卫与摘除必须在同一临界区完成，否则并发写穿可在检查与失效之间
// 提交新的 awaiting_upload（预检看不到却会被删）。

import (
	"errors"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// seedPurgePool 落 2 个 clean + 1 个 awaiting_upload（前缀 `alice/user/`），返回池。
func seedPurgePool(t *testing.T) *cache.Pool {
	t.Helper()
	pool := newTestPool(t)
	for _, e := range []cache.Entry{
		{Owner: "alice", Volume: "vol", Path: "alice/user/a.bin", Size: 3, State: cache.StateClean},
		{Owner: "alice", Volume: "vol", Path: "alice/user/b.bin", Size: 4, State: cache.StateClean},
		{Owner: "alice", Volume: "vol", Path: "alice/user/c.bin", Size: 5, State: cache.StateAwaitingUpload, RemoteExisted: true},
		{Owner: "alice", Volume: "vol", Path: "alice/user/other/d.bin", Size: 6, State: cache.StateClean},
	} {
		if err := pool.Commit(e); err != nil {
			t.Fatalf("Commit(%s): %v", e.Path, err)
		}
	}
	return pool
}

// TestPool_PurgePrefix_RejectsAwaitingUploadAtomically 锁定：守卫与摘除同临界区——force=false
// 命中 awaiting_upload 时返回哨兵 + 条数，且**一个条目都不删**；removed/bytes 恒为 0。
func TestPool_PurgePrefix_RejectsAwaitingUploadAtomically(t *testing.T) {
	t.Parallel()
	pool := seedPurgePool(t)
	removed, bytes, pending, err := pool.PurgePrefix("vol", "alice/user", false)
	if !errors.Is(err, cache.ErrAwaitingUploadPending) {
		t.Fatalf("err = %v, want ErrAwaitingUploadPending", err)
	}
	if removed != 0 || bytes != 0 || pending != 1 {
		t.Fatalf("拒绝分支 = (removed=%d bytes=%d pending=%d), want (0,0,1)", removed, bytes, pending)
	}
	if got := len(pool.Entries()); got != 4 {
		t.Fatalf("拒绝后条目数 = %d, want 4（不得删除任何条目）", got)
	}
}

// TestPool_PurgePrefix_PathPrefixRespectsSegmentBoundary 锁定前缀语义为**路径段边界**：
// 命中前缀对象本身与整棵子树（`alice/user/a` 命中 `alice/user/a` 与 `alice/user/a/b`），
// 但不误伤同级相似名（`alice/user/ab` 不命中）。同时锁定 removed/bytes 与实际摘除是
// **同一快照**（不是预检估算）。
func TestPool_PurgePrefix_PathPrefixRespectsSegmentBoundary(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	for _, e := range []cache.Entry{
		{Owner: "alice", Volume: "vol", Path: "alice/user/a", Size: 7, State: cache.StateClean},
		{Owner: "alice", Volume: "vol", Path: "alice/user/a/b", Size: 8, State: cache.StateClean},
		{Owner: "alice", Volume: "vol", Path: "alice/user/ab", Size: 9, State: cache.StateClean},
	} {
		if err := pool.Commit(e); err != nil {
			t.Fatalf("Commit(%s): %v", e.Path, err)
		}
	}
	removed, bytes, pending, err := pool.PurgePrefix("vol", "alice/user/a", true)
	if err != nil {
		t.Fatalf("PurgePrefix: %v", err)
	}
	if removed != 2 || bytes != 15 || pending != 0 {
		t.Fatalf("段边界子树 = (removed=%d bytes=%d pending=%d), want (2,15,0)", removed, bytes, pending)
	}
	left := pool.Entries()
	if len(left) != 1 || left[0].Path != "alice/user/ab" {
		t.Fatalf("剩余条目 = %+v，只应保留同级相似名 `alice/user/ab`", left)
	}
}

// TestPool_PurgePrefix_DoesNotHitSiblingPrefix 锁定 `alice/user` 不误伤 `alice/userX`
// （同类名的段边界判定）。
func TestPool_PurgePrefix_DoesNotHitSiblingPrefix(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	if err := pool.Commit(cache.Entry{
		Owner: "alice", Volume: "vol", Path: "alice/userX/keep.bin", Size: 2, State: cache.StateClean,
	}); err != nil {
		t.Fatalf("Commit(keep): %v", err)
	}
	if _, _, _, perr := pool.PurgePrefix("vol", "alice/user", true); perr != nil {
		t.Fatalf("PurgePrefix: %v", perr)
	}
	left := pool.Entries()
	if len(left) != 1 || left[0].Path != "alice/userX/keep.bin" {
		t.Fatalf("前缀 `alice/user` 误伤 `alice/userX`：entries=%+v，只应保留 `alice/userX/keep.bin`", left)
	}
}

// TestPool_PurgePrefix_ClearsCleanAndUnverifiedWithoutAwaitingUpload 锁定 C-1.3：前缀内只有
// clean + unverified、**没有** awaiting_upload 时，force=false 必须正常清空（不得误报
// ErrAwaitingUploadPending / 409），且 removed/bytes 精确等于实际摘除的同一快照。
func TestPool_PurgePrefix_ClearsCleanAndUnverifiedWithoutAwaitingUpload(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	for _, e := range []cache.Entry{
		{Owner: "alice", Volume: "vol", Path: "alice/user/a.bin", Size: 3, State: cache.StateClean},
		{Owner: "alice", Volume: "vol", Path: "alice/user/b.bin", Size: 5, State: cache.StateUnverified},
		{Owner: "alice", Volume: "vol", Path: "alice/user2/c.bin", Size: 7, State: cache.StateClean},
	} {
		if err := pool.Commit(e); err != nil {
			t.Fatalf("Commit(%s): %v", e.Path, err)
		}
	}

	removed, bytes, pending, err := pool.PurgePrefix("vol", "alice/user", false)
	if err != nil {
		t.Fatalf("无 awaiting_upload 的 clean+unverified 前缀不得报错：%v", err)
	}
	if removed != 2 || bytes != 8 || pending != 0 {
		t.Fatalf("PurgePrefix = (removed=%d bytes=%d pending=%d), want (2,8,0)", removed, bytes, pending)
	}
	left := pool.Entries()
	if len(left) != 1 || left[0].Path != "alice/user2/c.bin" {
		t.Fatalf("剩余条目 = %+v，只应保留前缀外的 `alice/user2/c.bin`", left)
	}
}

// TestPool_PurgePrefix_ErrorSentinels 锁定 closed/rebuilding 的哨兵与 nil 安全。
func TestPool_PurgePrefix_ErrorSentinels(t *testing.T) {
	t.Parallel()
	var nilPool *cache.Pool
	if _, _, _, err := nilPool.PurgePrefix("vol", "", true); !errors.Is(err, cache.ErrPoolClosed) {
		t.Fatalf("nil pool err = %v, want ErrPoolClosed", err)
	}
	pool := newTestPool(t)
	if err := pool.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, _, _, err := pool.PurgePrefix("vol", "", true); !errors.Is(err, cache.ErrPoolClosed) {
		t.Fatalf("closed pool err = %v, want ErrPoolClosed", err)
	}
}
