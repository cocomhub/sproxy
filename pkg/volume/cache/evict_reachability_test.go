// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

// evict_reachability_test.go 锁定「不可达条目优先淘汰」。
//
// 背景（2026-12-04 生产实测 + docs/designs/2026-12-04-cache-unresolved-origin-and-convergence.md）：
// 指向「落选容器 / 已不在索引的容器」的缓存副本无法解析回逻辑文件（`unresolved`），
// 它们不可读、纯占容量；旧实现只会按 LRU 等容量压力慢慢挤掉，缓存长期不满水位时会一直驻留。
//
// 设计：新增可选能力 `ReachabilityJudge`（未实现 ⇒ 全部可达，**零回归**）；
// 淘汰候选排序中，「不可达」优先于 priority/LRU。

import (
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// TestEvict_UnreachableEvictedBeforeNewerReachable 锁定「不可达优先于 LRU」：
// 即使可达条目更旧，也先淘汰不可达的。
func TestEvict_UnreachableEvictedBeforeNewerReachable(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	// 旧的可达条目（accessAt=1）与新一些的不可达条目（accessAt=100）。
	writeEntryAt(t, p, cache.EntryRef{Owner: "v", Volume: "v", Path: "v/old-reachable"}, "old", 1)
	writeEntryAt(t, p, cache.EntryRef{Owner: "v", Volume: "v", Path: "v/new-unreachable"}, "new", 100)

	// 判定：只有 new-unreachable 不可达。
	p.SetReachabilityJudge(func(ref cache.EntryRef) bool { return ref.Path != "v/new-unreachable" })

	res, err := p.EvictTo(0) // 释放全部
	if err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	if res.Entries == 0 {
		t.Fatal("应至少淘汰一条")
	}
	// 释放「全部」时两条都会被删；这里验证的是**第一条**就是不可达的。
	if len(res.Paths) == 0 || !strings.Contains(res.Paths[0], "new-unreachable") {
		t.Fatalf("首个被淘汰的应是不可达条目，实际 paths=%v", res.Paths)
	}
}

// TestEvict_NoJudgeKeepsLRUOrder 锁定「未注入判定时行为不变」（零回归）。
func TestEvict_NoJudgeKeepsLRUOrder(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	writeEntryAt(t, p, cache.EntryRef{Owner: "v", Volume: "v", Path: "v/oldest"}, "a", 1)
	writeEntryAt(t, p, cache.EntryRef{Owner: "v", Volume: "v", Path: "v/newer"}, "b", 100)
	res, err := p.EvictTo(0)
	if err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	if len(res.Paths) == 0 || !strings.Contains(res.Paths[0], "oldest") {
		t.Fatalf("未注入判定时应按 LRU（最早访问先删），实际 paths=%v", res.Paths)
	}
}
