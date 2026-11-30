// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

// cachedfs_part_policy_test.go 锁定 `policy[].part` 的接线语义（PartMode）：
//
//   - PartWindow（默认/零值）：Range 读未命中按 4 MiB 对齐窗口回源并落 Part 条目（回归）；
//   - PartWhole：
//     ① 不再**新建** Part 条目；
//     ② Range miss **直读请求区间**（不整文件回填、不落盘）；
//     ③ 既有 Part 条目（历史 PartWindow 写入 / secretdata 直写）**仍可命中**；
//     ④ 整文件 OpenRead 仍缓存完整条目，随后 Range 命中整文件。

import (
	"bytes"
	"context"
	"errors"
	"io"
	stdfs "io/fs"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// wholePartPolicy 构造一条「命中 .bin 即 PartWhole」的测试策略。
func wholePartPolicy(t *testing.T) *cache.Policy {
	t.Helper()
	return mustPolicy(t, cache.PolicyConfig{
		DefaultAction: cache.ActionCache,
		Rules: []cache.PolicyRule{{
			Match: `\.bin$`, Action: cache.ActionCache, Part: cache.PartWhole, Priority: 10,
		}},
	})
}

// countPartEntries 返回快照中 Part 条目数（辅助断言「不得新建 Part」）。
func countPartEntries(entries []cache.Entry) int {
	n := 0
	for _, e := range entries {
		if e.Part != nil {
			n++
		}
	}
	return n
}

// TestPartWhole_RangeMissReadsDirectlyAndStoresNoPart 锁定 PartWhole 的 Range miss 语义：
// 直读请求区间（回源参数恰好等于请求区间）、不落 Part、不整文件回填；整文件 OpenRead
// 仍缓存完整条目，随后 Range 命中整文件（不再回源）。
func TestPartWhole_RangeMissReadsDirectlyAndStoresNoPart(t *testing.T) {
	t.Parallel()
	const p = "alice/user/videos/a.bin"
	data := []byte("0123456789abcdef")
	inner := &rangeFakeFS{fakeFS: newFakeFS(map[string][]byte{p: data})}
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v", Policy: wholePartPolicy(t)})

	if got := readRange(t, f, p, 3, 4); string(got) != string(data[3:7]) {
		t.Fatalf("PartWhole Range 读内容 = %q，期望 %q", got, data[3:7])
	}
	if n := countPartEntries(pool.Entries()); n != 0 {
		t.Fatalf("PartWhole 不得新建 Part 条目：got %d 条", n)
	}
	calls := inner.rangeCalls()
	if len(calls) != 1 {
		t.Fatalf("Range miss 应恰好回源一次：calls=%+v", calls)
	}
	if calls[0].off != 3 || calls[0].size != 4 {
		t.Fatalf("PartWhole 必须直读请求区间 [3,7)：calls=%+v", calls)
	}
	// 第二次 Range 读同样不落 Part（仍直读）。
	if got := readRange(t, f, p, 1, 2); string(got) != string(data[1:3]) {
		t.Fatalf("二次 Range 读内容 = %q", got)
	}
	if n := countPartEntries(pool.Entries()); n != 0 {
		t.Fatalf("多次 Range miss 后仍不得新建 Part：got %d 条", n)
	}

	// 整文件 OpenRead 仍缓存完整条目（PartWhole 的核心价值）。
	if got := readAll(t, f, p); got != string(data) {
		t.Fatalf("整文件读内容 = %q", got)
	}
	e, ok := pool.Lookup(wholeRef(p))
	if !ok || e.State != cache.StateClean || e.Size != int64(len(data)) {
		t.Fatalf("整文件条目 = %+v ok=%v，期望 clean/size=%d", e, ok, len(data))
	}

	// 随后 Range 命中整文件条目：不再产生新的底层区间读。
	before := len(inner.rangeCalls())
	if got := readRange(t, f, p, 3, 4); string(got) != string(data[3:7]) {
		t.Fatalf("整文件缓存后 Range 内容 = %q", got)
	}
	if after := len(inner.rangeCalls()); after != before {
		t.Fatalf("Range 应命中整文件条目，底层区间读 %d -> %d", before, after)
	}
}

// TestPartWhole_RangeCrossWindowReadsExactSegments 锁定跨窗口请求也不新建 Part，且逐窗口
// 直读非对齐区间（内容连续正确）。
func TestPartWhole_RangeCrossWindowReadsExactSegments(t *testing.T) {
	t.Parallel()
	const p = "alice/user/videos/big.bin"
	data := bytes.Repeat([]byte{0x5A}, int(2*testWindow))
	inner := &rangeFakeFS{fakeFS: newFakeFS(map[string][]byte{p: data})}
	pool := newCachePool(t, 4*testWindow)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v", Policy: wholePartPolicy(t)})

	offset, size := testWindow-10, int64(30)
	if got := readRange(t, f, p, offset, size); !bytes.Equal(got, data[offset:offset+size]) {
		t.Fatal("跨窗口 Range 内容与源不一致")
	}
	if n := countPartEntries(pool.Entries()); n != 0 {
		t.Fatalf("跨窗口 PartWhole 也不得新建 Part：got %d 条", n)
	}
	calls := inner.rangeCalls()
	if len(calls) != 2 {
		t.Fatalf("跨窗口应逐窗口直读两次：calls=%+v", calls)
	}
	if calls[0] != (rangeCall{off: testWindow - 10, size: 10}) {
		t.Fatalf("首窗直读参数 = %+v", calls[0])
	}
	if calls[1] != (rangeCall{off: testWindow, size: 20}) {
		t.Fatalf("次窗直读参数 = %+v", calls[1])
	}
}

// TestPartWhole_RangeHitsExistingPartEntry 锁定「只停新建、不废读」：预置的 Part 条目
// （模拟历史 PartWindow 写入或 secretdata stage_downloader 直写）在 PartWhole 下仍被命中，
// 且条目不得被删除/失效。
func TestPartWhole_RangeHitsExistingPartEntry(t *testing.T) {
	t.Parallel()
	const p = "alice/user/videos/cached.bin"
	data := bytes.Repeat([]byte{0x33}, 64)
	inner := &rangeFakeFS{fakeFS: newFakeFS(map[string][]byte{p: data})}
	pool := newCachePool(t, 1<<20)
	partRef := cache.EntryRef{Owner: "alice", Volume: "v", Path: p,
		Part: &cache.Part{Window: 0, Off: 0, End: testWindow}}
	h, err := pool.BeginWrite(partRef, int64(len(data)))
	if err != nil {
		t.Fatalf("BeginWrite(part): %v", err)
	}
	if _, werr := h.Write(data); werr != nil {
		t.Fatalf("Write(part): %v", werr)
	}
	if cerr := h.Commit(int64(len(data)), cache.StateClean); cerr != nil {
		t.Fatalf("Commit(part): %v", cerr)
	}

	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v", Policy: wholePartPolicy(t)})
	if got := readRange(t, f, p, 10, 8); !bytes.Equal(got, data[10:18]) {
		t.Fatalf("既有 Part 命中内容不符：%q", got)
	}
	if calls := inner.rangeCalls(); len(calls) != 0 {
		t.Fatalf("既有 Part 命中不得回源：calls=%+v", calls)
	}
	if e, ok := pool.Lookup(partRef); !ok || e.State != cache.StateClean {
		t.Fatalf("既有 Part 条目不得被删除/失效：%+v ok=%v", e, ok)
	}
}

// TestPartWindow_ExplicitRuleStillStoresPart 锁定默认粒度回归：显式 PartWindow 规则下
// Range miss 仍按对齐窗口回源并落 Part 条目。
func TestPartWindow_ExplicitRuleStillStoresPart(t *testing.T) {
	t.Parallel()
	const p = "alice/user/videos/window.bin"
	data := bytes.Repeat([]byte{0x11}, int(testWindow)+32)
	inner := &rangeFakeFS{fakeFS: newFakeFS(map[string][]byte{p: data})}
	pool := newCachePool(t, 2*testWindow)
	pol := mustPolicy(t, cache.PolicyConfig{
		DefaultAction: cache.ActionCache,
		Rules: []cache.PolicyRule{{
			Match: `\.bin$`, Action: cache.ActionCache, Part: cache.PartWindow, Priority: 10,
		}},
	})
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v", Policy: pol})

	off := testWindow + 8
	if got := readRange(t, f, p, off, 8); !bytes.Equal(got, data[off:off+8]) {
		t.Fatal("PartWindow Range 内容不一致")
	}
	partRef := cache.EntryRef{Owner: "alice", Volume: "v", Path: p,
		Part: &cache.Part{Window: 1, Off: testWindow, End: 2 * testWindow}}
	if _, ok := pool.Lookup(partRef); !ok {
		t.Fatal("PartWindow 必须落对齐窗口 Part 条目")
	}
	calls := inner.rangeCalls()
	if len(calls) != 1 || calls[0].off != testWindow || calls[0].size != 32 {
		t.Fatalf("PartWindow 回源应对齐窗口 [%d,+32)：calls=%+v", testWindow, calls)
	}
}

// TestPartWhole_RangeBoundariesUnchanged 锁定 PartWhole 下边界语义不回归：
// size==0 空流成功且不触底层；负区间/溢出/越界/不存在仍报错。
func TestPartWhole_RangeBoundariesUnchanged(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.bin"
	data := []byte("0123456789")
	inner := &rangeFakeFS{fakeFS: newFakeFS(map[string][]byte{p: data})}
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v", Policy: wholePartPolicy(t)})
	ctx := context.Background()

	rc, err := f.OpenRangeRead(ctx, p, 5, 0)
	if err != nil {
		t.Fatalf("size=0 应为空区间成功: %v", err)
	}
	b, rerr := io.ReadAll(rc)
	_ = rc.Close()
	if rerr != nil {
		t.Fatalf("空区间读取: %v", rerr)
	}
	if len(b) != 0 {
		t.Fatalf("空区间应返回空流：%q", b)
	}
	// 空/非法区间不得回源（越界是 fail-open 特例，单独在下面验）。
	if calls := inner.rangeCalls(); len(calls) != 0 {
		t.Fatalf("空区间/非法区间不得回源：calls=%+v", calls)
	}
	// 越界 fail-open：缓存不得制造读失败（远端大小可能滞后），由 inner 决定结果。
	if rcOut, oerr := f.OpenRangeRead(ctx, p, 8, 5); oerr != nil && strings.Contains(oerr.Error(), "cache: 区间") {
		t.Fatalf("越界应由 inner 决定，不能由缓存报错: %v", oerr)
	} else if oerr == nil {
		_ = rcOut.Close()
	}
	if _, err := f.OpenRangeRead(ctx, p, -1, 1); err == nil {
		t.Fatal("负 offset 必须报错")
	}
	if _, err := f.OpenRangeRead(ctx, p, 0, -1); err == nil {
		t.Fatal("负 size 必须报错")
	}
	if _, err := f.OpenRangeRead(ctx, "alice/user/docs/missing.bin", 0, 1); !errors.Is(err, stdfs.ErrNotExist) {
		t.Fatalf("不存在的文件必须表达 ErrNotExist，got %v", err)
	}
}
