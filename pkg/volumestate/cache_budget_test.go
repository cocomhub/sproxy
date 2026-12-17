// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumestate

// cache_budget_test.go 钉住内存上界口径（2026-10-30）：缓存除「目录数」外还有**总条目预算**
// ——单个 10 万文件的目录也能吃掉全部内存，故超预算的单目录快照直接不缓存。

import (
	"context"
	"fmt"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

func mkEntries(n int) []syncpkg.Entry {
	out := make([]syncpkg.Entry, 0, n)
	for i := range n {
		out = append(out, syncpkg.Entry{Name: fmt.Sprintf("f%d.txt", i), Size: 1})
	}
	return out
}

// TestCache_RejectsOversizedSnapshot：单目录 entries 超过总预算 ⇒ 不缓存（回源）。
//
// 变异：删掉 putLocked 的 `size > maxTotalEntries` 判断 ⇒ 本用例红。
func TestCache_RejectsOversizedSnapshot(t *testing.T) {
	t.Parallel()
	c := New(Options{MaxEntries: 10, MaxTotalEntries: 5})
	key := cacheKey("vol", "huge")
	elem := c.pushFront(key, "vol", "huge", &DirSnapshot{Entries: mkEntries(6), Volume: "vol"})
	if elem != nil {
		t.Fatal("超过总预算的单目录快照不应被缓存")
	}
	if snap, _ := c.lookup(key); snap != nil {
		t.Fatal("超预算快照不应可命中")
	}
}

// TestCache_EvictsToTotalBudget：总条目超预算按 LRU 淘汰（目录数上限未触发）。
func TestCache_EvictsToTotalBudget(t *testing.T) {
	t.Parallel()
	c := New(Options{MaxEntries: 100, MaxTotalEntries: 5})
	k1, k2 := cacheKey("vol", "a"), cacheKey("vol", "b")
	c.pushFront(k1, "vol", "a", &DirSnapshot{Entries: mkEntries(3), Volume: "vol"})
	c.pushFront(k2, "vol", "b", &DirSnapshot{Entries: mkEntries(3), Volume: "vol"})
	if snap, _ := c.lookup(k1); snap != nil {
		t.Fatal("总条目超预算应淘汰最旧目录快照")
	}
	if snap, _ := c.lookup(k2); snap == nil {
		t.Fatal("最新目录快照应保留")
	}
	if got := c.totalEntries; got != 3 {
		t.Fatalf("淘汰后总条目应为 3，got %d", got)
	}
}

// TestCache_UpdatePathKeepsTotalEntriesInSync：写回**已存在**目录（更新分支）时 totalEntries
// 必须同步调整——否则预算计量漂移：持续**低估** ⇒ 超预算不淘汰（内存无界）；持续**高估** ⇒ 误淘汰。
//
// 触发路径：回源在锁外执行，两个并发 Get 对同一目录都会走到 store 的更新分支；且两次快照条目数可变。
// 变异：更新分支不调整 totalEntries（历史缺陷）⇒ 本用例红。
func TestCache_UpdatePathKeepsTotalEntriesInSync(t *testing.T) {
	t.Parallel()
	c := New(Options{MaxEntries: 100, MaxTotalEntries: 1000})
	c.store("vol", "d", &DirSnapshot{Entries: mkEntries(2), Volume: "vol"})
	c.store("vol", "d", &DirSnapshot{Entries: mkEntries(5), Volume: "vol"})
	if got := c.totalEntries; got != 5 {
		t.Fatalf("更新后 totalEntries 应为 5，got %d（计量漂移）", got)
	}
}

// TestCache_StoreOversizedDoesNotNukeOthers：经 store 写入的超预算单目录快照不得连带清空已有缓存
// （与 pushFront 同口径：拒绝入场）；否则一个巨型目录会把整个缓存打空。
//
// 变异：store 缺 `size > maxTotalEntries` 判断 ⇒ 巨型快照插入后触发淘汰，把「a」挤掉 ⇒ 本用例红。
func TestCache_StoreOversizedDoesNotNukeOthers(t *testing.T) {
	t.Parallel()
	c := New(Options{MaxEntries: 100, MaxTotalEntries: 5})
	c.store("vol", "a", &DirSnapshot{Entries: mkEntries(3), Volume: "vol"})
	c.store("vol", "huge", &DirSnapshot{Entries: mkEntries(6), Volume: "vol"})
	if snap, _ := c.lookup(cacheKey("vol", "a")); snap == nil {
		t.Fatal("超预算快照不应挤占/清空已有缓存条目")
	}
	if snap, _ := c.lookup(cacheKey("vol", "huge")); snap != nil {
		t.Fatal("超预算的单目录快照不应被缓存")
	}
	if got := c.totalEntries; got != 3 {
		t.Fatalf("totalEntries 应仍为 3，got %d", got)
	}
}

// TestCache_RefreshAllResetsTotalEntries：RefreshAll 直接清空 LRU ⇒ 必须把 totalEntries 一并归零。
//
// 否则计量残留为「幽灵占用」：evictLocked 按 totalEntries 判预算，残留让可用容量被**永久压缩**
// （清空后 lru 为空，任何 removeElemLocked 都无从扣减 ⇒ 残留永不收敛）。RefreshAll 是用户显式
// 重建入口（`POST /api/volumes/refresh` 无 volume / `sclient volume refresh` 无参）。
//
// 变异：RefreshAll 不归零 totalEntries（历史缺陷）⇒ 本用例红。
func TestCache_RefreshAllResetsTotalEntries(t *testing.T) {
	t.Parallel()
	c := New(Options{MaxEntries: 100, MaxTotalEntries: 10})
	c.store("vol", "a", &DirSnapshot{Entries: mkEntries(6), Volume: "vol"})
	if got := c.totalEntries; got != 6 {
		t.Fatalf("前置：totalEntries 应为 6，got %d", got)
	}
	if err := c.RefreshAll(context.Background()); err != nil {
		t.Fatalf("RefreshAll: %v", err)
	}
	if got := c.totalEntries; got != 0 {
		t.Fatalf("RefreshAll 后 totalEntries 必须归零，got %d（残留会永久压缩可用容量）", got)
	}
	// 预算应完整可用：再写入恰好占满预算的快照必须保留，不被残留计量挤掉。
	c.store("vol", "b", &DirSnapshot{Entries: mkEntries(10), Volume: "vol"})
	if snap, _ := c.lookup(cacheKey("vol", "b")); snap == nil {
		t.Fatal("RefreshAll 后预算应完整可用，新快照不应被残留计量挤掉")
	}
}
