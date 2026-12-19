// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

import (
	"bytes"
	"context"
	"io"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// TestExactRangeRead_SkipsWindowFillButHitsExistingPart 锁定精确区间读标记：
// PartWindow 默认策略下，带 WithExactRangeRead 的 miss 只直读请求区间、不落 4MiB Part；
// 既有 Part 条目仍命中；不带标记的后续 Range 回归默认窗口Part回填。
func TestExactRangeRead_SkipsWindowFillButHitsExistingPart(t *testing.T) {
	t.Parallel()
	const p = "alice/user/videos/small.bin"
	data := bytes.Repeat([]byte{0x2A}, 128)
	inner := &rangeFakeFS{fakeFS: newFakeFS(map[string][]byte{p: data})}
	pool := newCachePool(t, 1<<20)
	pol := mustPolicy(t, cache.PolicyConfig{
		DefaultAction: cache.ActionCache,
		Rules: []cache.PolicyRule{{
			Match: `\.bin$`, Action: cache.ActionCache, Part: cache.PartWindow, Priority: 10,
		}},
	})
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v", Policy: pol})

	readCtx := func(ctx context.Context, off, n int64) []byte {
		t.Helper()
		rc, err := f.OpenRangeRead(ctx, p, off, n)
		if err != nil {
			t.Fatalf("OpenRangeRead(%d,%d): %v", off, n, err)
		}
		got, rerr := io.ReadAll(rc)
		_ = rc.Close()
		if rerr != nil {
			t.Fatalf("ReadAll(%d,%d): %v", off, n, rerr)
		}
		return got
	}

	exactCtx := cache.WithExactRangeRead(context.Background())
	if got := readCtx(exactCtx, 10, 8); !bytes.Equal(got, data[10:18]) {
		t.Fatalf("精确区间读内容不符: %q", got)
	}
	calls := inner.rangeCalls()
	if len(calls) != 1 || calls[0] != (rangeCall{off: 10, size: 8}) {
		t.Fatalf("精确区间读应直读请求区间 [10,18)：calls=%+v", calls)
	}
	if n := countPartEntries(pool.Entries()); n != 0 {
		t.Fatalf("精确区间读 miss 不得落窗口 Part：got %d 条", n)
	}

	// 不带标记：回归默认 PartWindow 对齐窗口回填（小文件窗口裁剪到 128B）。
	if got := readRange(t, f, p, 20, 8); !bytes.Equal(got, data[20:28]) {
		t.Fatalf("默认 Range 读内容不符: %q", got)
	}
	if n := countPartEntries(pool.Entries()); n != 1 {
		t.Fatalf("默认 PartWindow 应落 1 条 Part：got %d", n)
	}
	calls = inner.rangeCalls()
	if len(calls) != 2 || calls[1] != (rangeCall{off: 0, size: 128}) {
		t.Fatalf("默认 PartWindow 应按对齐窗口回源 [0,128)：calls=%+v", calls)
	}

	// 已有 Part 时，精确区间标记仍应命中本地条目（不新增回源）。
	if got := readCtx(exactCtx, 30, 8); !bytes.Equal(got, data[30:38]) {
		t.Fatalf("精确区间读应命中既有 Part：%q", got)
	}
	if calls2 := inner.rangeCalls(); len(calls2) != 2 {
		t.Fatalf("既有 Part 命中不应新增回源：calls=%+v", calls2)
	}
}

// TestExactRangeRead_RangeIntent 锁定请求级精确读（sync.RangeIntent.ExactRead）：
// 不写缓存窗口标记也能让 CachedFS miss 走 PartWhole 直读请求区间、不落 4MiB Part；
// 非精确（如已提升为顺序缓存）的 RangeIntent 保持默认 PartWindow 回填。
func TestExactRangeRead_RangeIntent(t *testing.T) {
	t.Parallel()
	const p = "alice/user/videos/medium.bin"
	data := bytes.Repeat([]byte{0x3C}, 256)
	inner := &rangeFakeFS{fakeFS: newFakeFS(map[string][]byte{p: data})}
	pool := newCachePool(t, 1<<20)
	pol := mustPolicy(t, cache.PolicyConfig{
		DefaultAction: cache.ActionCache,
		Rules: []cache.PolicyRule{{
			Match: `\.bin$`, Action: cache.ActionCache, Part: cache.PartWindow, Priority: 10,
		}},
	})
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v", Policy: pol})

	exactCtx := syncpkg.WithRangeIntent(context.Background(), syncpkg.RangeIntent{Offset: 32, Length: 16, ExactRead: true})
	rc, err := f.OpenRangeRead(exactCtx, p, 32, 16)
	if err != nil {
		t.Fatalf("OpenRangeRead(exact): %v", err)
	}
	got, rerr := io.ReadAll(rc)
	_ = rc.Close()
	if rerr != nil || !bytes.Equal(got, data[32:48]) {
		t.Fatalf("精确 intent 内容不符: len=%d err=%v", len(got), rerr)
	}
	if calls := inner.rangeCalls(); len(calls) != 1 || calls[0] != (rangeCall{off: 32, size: 16}) {
		t.Fatalf("精确 intent 应直读 [32,48)：calls=%+v", calls)
	}
	if n := countPartEntries(pool.Entries()); n != 0 {
		t.Fatalf("精确 intent miss 不得落 Part：got %d 条", n)
	}

	promotedCtx := syncpkg.WithRangeIntent(context.Background(), syncpkg.RangeIntent{Offset: 64, Length: 16, PromoteCache: true})
	if got := readCtx(t, f, promotedCtx, p, 64, 16); !bytes.Equal(got, data[64:80]) {
		t.Fatalf("顺序提升后内容不符: %q", got)
	}
	if n := countPartEntries(pool.Entries()); n != 1 {
		t.Fatalf("非精确/顺序提升的 RangeIntent 应回归 PartWindow 落 1 条：got %d", n)
	}
}

func readCtx(t *testing.T, f *cache.CachedFS, ctx context.Context, p string, off, n int64) []byte {
	t.Helper()
	rc, err := f.OpenRangeRead(ctx, p, off, n)
	if err != nil {
		t.Fatalf("OpenRangeRead: %v", err)
	}
	got, rerr := io.ReadAll(rc)
	_ = rc.Close()
	if rerr != nil {
		t.Fatalf("ReadAll: %v", rerr)
	}
	return got
}
