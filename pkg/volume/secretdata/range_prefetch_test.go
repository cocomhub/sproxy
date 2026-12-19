// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"bytes"
	"context"
	"io"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
)

// TestShouldPrefetchWholeChunk 锁定范围感知预取判据（纯函数）：
// 仅当请求与块相交覆盖 ≥ 半块、块 ≤ 明文缓存预算且块有效时才允许整块预取；
// 小范围读/无交集/超预算都必须走段级 Range 读。
func TestShouldPrefetchWholeChunk(t *testing.T) {
	t.Parallel()
	const mib = int64(1 << 20)
	ci := shardseal.ChunkInfo{Offset: 0, OrigSize: 4 * mib}
	cases := []struct {
		name        string
		ci          shardseal.ChunkInfo
		offset, end int64
		budget      int64
		want        bool
	}{
		{name: "4KiB 小范围", ci: ci, offset: 0, end: 4 << 10, budget: 64 * mib, want: false},
		{name: "略小于半块", ci: ci, offset: 0, end: 2*mib - 1, budget: 64 * mib, want: false},
		{name: "恰好半块", ci: ci, offset: 0, end: 2 * mib, budget: 64 * mib, want: true},
		{name: "整块", ci: ci, offset: 0, end: 4 * mib, budget: 64 * mib, want: true},
		{name: "无交集", ci: ci, offset: 4 * mib, end: 5 * mib, budget: 64 * mib, want: false},
		{name: "缓存关闭/预算 0", ci: ci, offset: 0, end: 4 * mib, budget: 0, want: false},
		{name: "块超预算", ci: ci, offset: 0, end: 4 * mib, budget: mib, want: false},
		{name: "非法块大小", ci: shardseal.ChunkInfo{Offset: 0, OrigSize: 0}, offset: 0, end: 1, budget: 64 * mib, want: false},
		{name: "块偏移非零-恰好半块", ci: shardseal.ChunkInfo{Offset: 1000, OrigSize: 4 * mib}, offset: 1000, end: 1000 + 2*mib, budget: 64 * mib, want: true},
		{name: "块偏移非零-小范围", ci: shardseal.ChunkInfo{Offset: 1000, OrigSize: 4 * mib}, offset: 1000, end: 1000 + 64<<10, budget: 64 * mib, want: false},
	}
	for _, tc := range cases {
		if got := shouldPrefetchWholeChunk(tc.ci, tc.offset, tc.end, tc.budget); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestShouldUseExactRangeRead 锁定精确区间（不预填窗口缓存）标记判据：
// 非整块预取路径下的小范围（<2MiB）才标记；整块预取/大范围/非法 span 不标记。
func TestShouldUseExactRangeRead(t *testing.T) {
	t.Parallel()
	const mib = int64(1 << 20)
	cases := []struct {
		name          string
		offset, end   int64
		prefetchWhole bool
		want          bool
	}{
		{name: "4KiB 小范围", offset: 0, end: 4 << 10, want: true},
		{name: "64KiB 小范围", offset: 8 * mib, end: 8*mib + 64<<10, want: true},
		{name: "首窗 256KiB", offset: 0, end: 256 << 10, want: true},
		{name: "次窗 512KiB 不标记", offset: 0, end: 512 << 10, want: false},
		{name: "1MiB 不标记", offset: 0, end: mib, want: false},
		{name: "略小于 2MiB 不标记", offset: 0, end: 2*mib - 1, want: false},
		{name: "顺序窗口 4MiB 不标记", offset: 0, end: 4 * mib, want: false},
		{name: "整块预取不标记", offset: 0, end: 4 << 10, prefetchWhole: true, want: false},
		{name: "零跨度为 false", offset: 10, end: 10, want: false},
	}
	for _, tc := range cases {
		if got := shouldUseExactRangeRead(tc.offset, tc.end, tc.prefetchWhole); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestBlockletCache_SmallRangeDoesNotPrefetchWholeChunk 锁定 2026-12-19 修复：
// 4KiB 小范围冷读只拉目标 blocklet 段 + salt（远小于整块），且不写整块明文缓存。
func TestBlockletCache_SmallRangeDoesNotPrefetchWholeChunk(t *testing.T) {
	t.Parallel()
	fs, inner, content := newCacheEnv(t, 0)
	beforeReads := inner.reads.Load()
	beforeBytes := inner.rangeBytes.Load()

	rc, err := fs.OpenRangeRead(context.Background(), "big.bin", 0, 4096)
	if err != nil {
		t.Fatalf("OpenRangeRead: %v", err)
	}
	got, rerr := io.ReadAll(rc)
	_ = rc.Close()
	if rerr != nil {
		t.Fatalf("ReadAll: %v", rerr)
	}
	if !bytes.Equal(got, content[:4096]) {
		t.Fatalf("小范围读内容不一致: len=%d", len(got))
	}
	deltaReads := inner.reads.Load() - beforeReads
	deltaBytes := inner.rangeBytes.Load() - beforeBytes
	if deltaReads > 2 {
		t.Fatalf("小范围读底层 Range 请求过多: %d（期望 salt + 目标段 ≤2）", deltaReads)
	}
	if deltaBytes >= 1<<20 {
		t.Fatalf("4KiB 读不应拉整块：底层 Range 字节=%d（应 <1MiB，目标 blocklet 256KiB + salt）", deltaBytes)
	}

	fs.mu.RLock()
	e, ok := fs.index["big.bin"]
	fs.mu.RUnlock()
	if !ok || e.meta == nil || len(e.meta.Chunks) == 0 {
		t.Fatal("索引缺少 big.bin meta")
	}
	key := fs.chunkPlainCacheKey(e, e.meta.Chunks[0])
	if _, cached := fs.blockCache.Get(key); cached {
		t.Fatal("小范围读不得写入整块明文缓存")
	}
}
