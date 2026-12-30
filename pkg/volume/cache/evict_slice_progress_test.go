// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

// evict_slice_progress_test.go 锁定「时间片不得零进展」——否则 `EvictTo` 会**中途中止**。
//
// 缺陷（2026-12-14 CI 实测）：`detachGroupSlice` 的时间片预算检查写在 `done++` **之前**：
//
//	for _, g := range groups {
//	    if batch.bytes >= overage || time.Now().After(deadline) { break }
//	    done++
//	    ...
//	}
//
// `deadline` 在进循环前刚取 `now + 1ms`。若此刻发生一次 >1ms 的停顿（GC STW / 调度抢占，
// CI `-race` 高负载下常态），首次检查就超预算 ⇒ `done == 0` ⇒ `detachGroups` 误判
// 「本片无进展」而 `break` ⇒ **整轮淘汰提前结束**：CI 里 `EvictTo(0)` 只淘汰了约 1/3
// （`淘汰后亲和必须清空：1348`，剩 1348/2000 个文件未处理）。
//
// 修复语义：预算只用来「让出锁」，不能用来「零进展退出」——每片至少处理一组。

import (
	"context"
	"strconv"
	"testing"
)

// TestEvict_ZeroProgressSliceStillMakesProgress 预算在进循环前就已耗尽 ⇒ 仍必须推进。
//
// `evictSliceBudget = -1` 让 deadline 恒在过去（预算耗尽的最极端形态）；旧实现第一片
// 就 `done == 0` 中止 ⇒ 0 条被淘汰、亲和一个都没清。
func TestEvict_ZeroProgressSliceStillMakesProgress(t *testing.T) {
	t.Parallel()
	p, _, _ := newPerfPool(t, 0)
	const files = 20
	for i := range files {
		ref := EntryRef{Owner: "o", Volume: "v", Path: "o/user/slice-" + strconv.Itoa(i)}
		writeInternalClean(t, p, ref, "x")
	}
	if n := affinityLen(p); n != files {
		t.Fatalf("夹具应有 %d 个亲和，got %d", files, n)
	}
	// 预算恒耗尽（模拟「刚取到 deadline 就被停顿超过 1ms」）。
	p.evictSliceBudget = -1

	res, err := p.EvictTo(0)
	if err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	if res.Entries == 0 {
		t.Fatal("预算耗尽不得让整轮淘汰零进展退出（每片至少要处理一组）")
	}
	if n := affinityLen(p); n != 0 {
		t.Fatalf("淘汰后亲和必须清空（中途中止会留下未处理的文件组）：%d/%d", n, files)
	}
}

// TestEvict_ZeroProgressSliceKeepsOtherLimits 预算耗尽时仍要遵守取消/关闭语义。
func TestEvict_ZeroProgressSliceKeepsOtherLimits(t *testing.T) {
	t.Parallel()
	p, _, _ := newPerfPool(t, 0)
	writeInternalClean(t, p, EntryRef{Owner: "o", Volume: "v", Path: "o/user/cancel-0"}, "x")
	p.evictSliceBudget = -1

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// 已取消的 ctx ⇒ 不得摘除任何条目（早退语义不变）。
	if _, err := p.evictToCtx(ctx, -1, 0); err != nil {
		t.Fatalf("evictToCtx: %v", err)
	}
	if n := affinityLen(p); n != 1 {
		t.Fatalf("取消的淘汰不得动条目，亲和应为 1，got %d", n)
	}
}
