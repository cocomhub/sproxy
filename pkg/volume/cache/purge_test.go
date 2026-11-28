// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

// purge_test.go 钉住运维清空的**原子语义**（任务 17 第 2 轮审查）：
// 统计、local_only 守卫与摘除必须在同一临界区完成，否则并发写穿可在检查与失效之间
// 提交新的 local_only（预检看不到却会被删）。

import (
	"errors"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// seedPurgePool 落 2 个 clean + 1 个 local_only（前缀 `alice/user/`），返回池。
func seedPurgePool(t *testing.T) *cache.Pool {
	t.Helper()
	pool := newTestPool(t)
	for _, e := range []cache.Entry{
		{Owner: "alice", Volume: "vol", Path: "alice/user/a.bin", Size: 3, State: cache.StateClean},
		{Owner: "alice", Volume: "vol", Path: "alice/user/b.bin", Size: 4, State: cache.StateClean},
		{Owner: "alice", Volume: "vol", Path: "alice/user/c.bin", Size: 5, State: cache.StateLocalOnly, RemoteExisted: true},
		{Owner: "alice", Volume: "vol", Path: "alice/user/other/d.bin", Size: 6, State: cache.StateClean},
	} {
		if err := pool.Commit(e); err != nil {
			t.Fatalf("Commit(%s): %v", e.Path, err)
		}
	}
	return pool
}

// TestPool_PurgePrefix_RejectsLocalOnlyAtomically 锁定：守卫与摘除同临界区——force=false
// 命中 local_only 时返回哨兵 + 条数，且**一个条目都不删**；removed/bytes 恒为 0。
func TestPool_PurgePrefix_RejectsLocalOnlyAtomically(t *testing.T) {
	t.Parallel()
	pool := seedPurgePool(t)
	removed, bytes, pending, err := pool.PurgePrefix("vol", "alice/user", false)
	if !errors.Is(err, cache.ErrLocalOnlyPending) {
		t.Fatalf("err = %v, want ErrLocalOnlyPending", err)
	}
	if removed != 0 || bytes != 0 || pending != 1 {
		t.Fatalf("拒绝分支 = (removed=%d bytes=%d pending=%d), want (0,0,1)", removed, bytes, pending)
	}
	if got := len(pool.Entries()); got != 4 {
		t.Fatalf("拒绝后条目数 = %d, want 4（不得删除任何条目）", got)
	}
}

// TestPool_PurgePrefix_ReturnsCountsFromOneSnapshot 锁定：force=true 时 removed/bytes 与
// 实际摘除是**同一快照**（不是预检估算），且前缀语义为路径段边界（`alice/user` 命中子目录
// 但 `alice/userX` 不命中）。
func TestPool_PurgePrefix_ReturnsCountsFromOneSnapshot(t *testing.T) {
	t.Parallel()
	pool := seedPurgePool(t)
	removed, bytes, pending, err := pool.PurgePrefix("vol", "alice/user", true)
	if err != nil {
		t.Fatalf("PurgePrefix: %v", err)
	}
	if removed != 4 || bytes != 18 || pending != 1 {
		t.Fatalf("force 分支 = (removed=%d bytes=%d pending=%d), want (4,18,1)", removed, bytes, pending)
	}
	if got := pool.Entries(); len(got) != 0 {
		t.Fatalf("force 后残留条目 = %+v", got)
	}
	// 同池其它卷/其它前缀不受影响。
	if err := pool.Commit(cache.Entry{
		Owner: "alice", Volume: "vol", Path: "alice/userX/keep.bin", Size: 2, State: cache.StateClean,
	}); err != nil {
		t.Fatalf("Commit(keep): %v", err)
	}
	if _, _, _, perr := pool.PurgePrefix("vol", "alice/user", true); perr != nil {
		t.Fatalf("PurgePrefix(keep scope): %v", perr)
	}
	if got := len(pool.Entries()); got != 1 {
		t.Fatalf("前缀 `alice/user` 误伤 `alice/userX`：entries=%d, want 1", got)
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
