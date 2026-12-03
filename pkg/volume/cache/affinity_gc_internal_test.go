// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

// affinity_gc_internal_test.go 钉住 P2-9：文件级亲和只应按「文件仍有缓存条目」存在。
// 淘汰/失效/自愈把一个文件的全部条目摘掉后，必须释放对应亲和——否则历史路径会单调堆积
// （百万路径量级下达到百 MB 级，且与条目数脱钩）。

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// affinityLen 返回选盘器当前持有的文件亲和条数。
func affinityLen(p *Pool) int {
	p.sel.mu.RLock()
	defer p.sel.mu.RUnlock()
	return len(p.sel.affinity)
}

// TestSelector_AffinityReleasedWhenFileGone 覆盖失效与淘汰两条回收路径。
func TestSelector_AffinityReleasedWhenFileGone(t *testing.T) {
	t.Parallel()
	p, _, _ := newPerfPool(t, 0)
	ref := EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	writeInternalClean(t, p, ref, "payload")
	if _, bound := p.sel.Affinity(ref); !bound {
		t.Fatal("前置：写入后应建立文件亲和")
	}
	if n := affinityLen(p); n != 1 {
		t.Fatalf("前置亲和数 = %d，期望 1", n)
	}

	// 失效：条目全部摘除后亲和无意义。
	if err := p.InvalidatePrefix(ref.Volume, ref.Path); err != nil {
		t.Fatalf("InvalidatePrefix: %v", err)
	}
	if _, bound := p.sel.Affinity(ref); bound {
		t.Fatal("条目已全部失效，亲和必须释放")
	}
	if n := affinityLen(p); n != 0 {
		t.Fatalf("失效后亲和数 = %d，期望 0", n)
	}

	// 淘汰：同样释放。
	ref2 := EntryRef{Owner: "o", Volume: "v", Path: "o/user/b"}
	writeInternalClean(t, p, ref2, "payload")
	if n := affinityLen(p); n != 1 {
		t.Fatalf("二次写入后亲和数 = %d，期望 1", n)
	}
	if _, err := p.EvictTo(0); err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	if _, bound := p.sel.Affinity(ref2); bound {
		t.Fatal("条目已被淘汰，亲和必须释放")
	}
	if n := affinityLen(p); n != 0 {
		t.Fatalf("淘汰后亲和数 = %d，期望 0", n)
	}

	// 自愈：物理文件缺失（Lookup 摘除 clean 记录）同样释放亲和。
	ref3 := EntryRef{Owner: "o", Volume: "v", Path: "o/user/c"}
	writeInternalClean(t, p, ref3, "payload")
	full := filepath.Join(p.Root(0), filepath.FromSlash(ref3.LocalName()))
	if err := os.Remove(full); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, ok := p.Lookup(ref3); ok {
		t.Fatal("物理文件缺失时不得命中")
	}
	if _, bound := p.sel.Affinity(ref3); bound {
		t.Fatal("自愈摘除记录后亲和必须释放")
	}
	if n := affinityLen(p); n != 0 {
		t.Fatalf("自愈后亲和数 = %d，期望 0", n)
	}
}

// TestSelector_AffinityKeptWhileAwaitingUploadRemains 锁定反向约束：失效 clean 条目时若同文件
// 还有 awaiting_upload（待补传的唯一副本），亲和不释放（该文件仍占缓存与补传义务）。
func TestSelector_AffinityKeptWhileAwaitingUploadRemains(t *testing.T) {
	t.Parallel()
	p, _, _ := newPerfPool(t, 0)
	ref := EntryRef{Owner: "o", Volume: "v", Path: "o/user/keep"}
	writeInternalClean(t, p, ref, "payload")
	// 同文件窗口部分条目 + awaiting_upload 整文件记录（不经物理写入，只锁亲和语义）。
	lo := Entry{Owner: ref.Owner, Volume: ref.Volume, Path: ref.Path, Size: 3,
		State: StateAwaitingUpload, Storage: 0}
	if err := p.Commit(lo); err != nil {
		t.Fatalf("Commit(awaiting_upload): %v", err)
	}
	other := EntryRef{Owner: "o", Volume: "v", Path: "o/user/other"}
	writeInternalClean(t, p, other, "payload")
	if n := affinityLen(p); n != 2 {
		t.Fatalf("两个文件的亲和数 = %d，期望 2", n)
	}
	// 只失效 other：它的条目全没了 ⇒ 亲和释放；keep 的 awaiting_upload 仍在 ⇒ 保留。
	if err := p.InvalidatePrefix(other.Volume, other.Path); err != nil {
		t.Fatalf("InvalidatePrefix: %v", err)
	}
	if _, bound := p.sel.Affinity(other); bound {
		t.Fatal("other 条目已全部失效，亲和必须释放")
	}
	if _, bound := p.sel.Affinity(ref); !bound {
		t.Fatal("keep 仍有 awaiting_upload 副本，亲和必须保留")
	}
	if n := affinityLen(p); n != 1 {
		t.Fatalf("亲和数 = %d，期望 1", n)
	}
}

// TestEvict_AffinityUnbindDoesNotQueryKeysPerEntry 锁定 P2-9 修复后的成本结构：淘汰路径上
// 整组摘除已保证「该文件无任何条目」，直接释放亲和即可；不得按条目调用 `KeysForFile`
// （旧实现在每个时间片拿累积批次逐条建索引 + 排序，20 万条目淘汰 2.1s → 9.5s）。
func TestEvict_AffinityUnbindDoesNotQueryKeysPerEntry(t *testing.T) {
	t.Parallel()
	p, store, _ := newPerfPool(t, 2000)
	before := 0
	for i := range 2000 {
		// 每个文件两条条目（完整 + 一个窗口部分条目），确保「按条目调用」会被放大识别。
		ref := EntryRef{Owner: "o", Volume: "v", Path: "o/user/f-" + strconv.Itoa(i)}
		writeInternalClean(t, p, ref, "x")
		part := &Part{Window: 0, Off: 0, End: windowSize}
		if err := p.Commit(Entry{Owner: ref.Owner, Volume: ref.Volume, Path: ref.Path, Part: part,
			Size: 1, State: StateClean, Storage: 0}); err != nil {
			t.Fatalf("Commit(part %d): %v", i, err)
		}
	}
	before = int(store.keysForFileCalls.Load())
	if _, err := p.EvictTo(0); err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	if calls := int(store.keysForFileCalls.Load()) - before; calls != 0 {
		t.Fatalf("淘汰不得按条目调用 KeysForFile：calls=%d（条目数=%d）", calls, 4000)
	}
	if n := affinityLen(p); n != 0 {
		t.Fatalf("淘汰后亲和必须清空：%d", n)
	}
}
