// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

// access_lru_test.go 钉住 Important-3：读命中推进 accessAt（LRU 依据），淘汰按**访问序**
// 而非写入序。

import (
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// TestOpenEntry_HitAdvancesAccessAt 锁定命中路径刷新 accessAt：把 accessAt 回退到过去后，
// 一次命中必须把它前进到当前秒。
func TestOpenEntry_HitAdvancesAccessAt(t *testing.T) {
	t.Parallel()
	pool := newCachePool(t, 1<<20)
	ref := wholeRef("alice/user/a.bin")
	storeEntry(t, pool, ref.Path, []byte("data"), cache.StateClean)
	rec, ok := pool.Lookup(ref)
	if !ok {
		t.Fatal("前置：条目必须存在")
	}
	// 回退到过去（写入时刻可能已是当前秒，不能作为「未推进」的前置）。
	if err := pool.Commit(cache.Entry{
		Owner: ref.Owner, Volume: ref.Volume, Path: ref.Path, Size: rec.Size, MTime: rec.MTime,
		State: cache.StateClean, Storage: 0, AccessAt: 1,
	}); err != nil {
		t.Fatalf("Commit(rewind): %v", err)
	}

	rc, hit := pool.OpenEntry(ref)
	if !hit {
		t.Fatal("OpenEntry 应命中")
	}
	_ = rc.Close()

	after, ok := pool.Lookup(ref)
	if !ok {
		t.Fatal("命中后条目仍在")
	}
	if after.AccessAt <= 1 {
		t.Fatalf("命中后 AccessAt 必须前进：%d", after.AccessAt)
	}
	if after.AccessAt < time.Now().Unix()-1 {
		t.Fatalf("命中后 AccessAt 应接近当前秒：%d", after.AccessAt)
	}
}

// TestCachedFS_WholeReadHitAdvancesAccessAt 锁定 CachedFS 整文件读命中同样推进 accessAt
// （不止 Pool.OpenEntry 一个入口）。
func TestCachedFS_WholeReadHitAdvancesAccessAt(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	inner := newFakeFS(map[string][]byte{p: []byte("payload")})
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	readAll(t, f, p) // 未命中 → 回填（AccessAt = 现在）
	first, ok := entriesOf(t, pool, p)
	if !ok {
		t.Fatal("回填后必须有条目")
	}
	// 把 accessAt 退回到过去，模拟「很久没读过的热门条目」；命中一次必须把它推回现在。
	if err := pool.Commit(cache.Entry{
		Owner: "alice", Volume: "v", Path: p, Size: first.Size, MTime: first.MTime,
		State: cache.StateClean, Storage: 0, AccessAt: 1,
	}); err != nil {
		t.Fatalf("Commit(rewind): %v", err)
	}
	readAll(t, f, p) // 命中
	after, ok := entriesOf(t, pool, p)
	if !ok {
		t.Fatal("命中后条目仍在")
	}
	if after.AccessAt <= 1 {
		t.Fatalf("整文件读命中必须推进 accessAt：%d", after.AccessAt)
	}
}

// TestEvict_OrdersByAccessNotWrite 锁定 LRU 名实相符：A 写入早但频繁访问、B 写入晚但从不
// 访问 ⇒ 容量淘汰 B 而非 A。
func TestEvict_OrdersByAccessNotWrite(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	refA := evictRef("o/user/a")
	refB := evictRef("o/user/b")
	storeClean(t, env.pool, refA, 1000)
	storeClean(t, env.pool, refB, 1000)

	// A 被访问（accessAt 推进到当前秒，远晚于两者的写入时刻——AccessAt 由 Commit 写为
	// 写入时刻，两次写入相差毫秒但在秒级精度下可能相同，故这里显式推进到「更晚的秒」）。
	now := time.Now().Unix()
	env.store.UpdateAccess(refA, now+100)

	if _, err := env.pool.EvictTo(1000); err != nil { // 淘汰 1000 字节：只够选中一个摘要
		t.Fatalf("EvictTo: %v", err)
	}
	if _, ok := env.pool.Lookup(refA); !ok {
		t.Fatal("频繁访问的 A 不得先被淘汰（LRU 应选最久未访问者）")
	}
	if _, ok := env.pool.Lookup(refB); ok {
		t.Fatal("从不访问的 B 应先被淘汰")
	}
}
