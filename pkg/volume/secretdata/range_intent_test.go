// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"bytes"
	"context"
	"io"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

func TestPrefetchWholeForRequest_ExactIntentSuppresses(t *testing.T) {
	t.Parallel()
	const mib = int64(1 << 20)
	ci := shardseal.ChunkInfo{Offset: 0, OrigSize: 4 * mib}
	if !prefetchWholeForRequest(context.Background(), ci, 0, 4*mib, 64*mib) {
		t.Fatal("无 intent 时半块以上仍应允许整块预取")
	}
	promoted := syncpkg.WithRangeIntent(context.Background(), syncpkg.RangeIntent{PromoteCache: true})
	if !prefetchWholeForRequest(promoted, ci, 0, 4*mib, 64*mib) {
		t.Fatal("顺序提升（非 ExactRead）不应关闭整块预取")
	}
	exact := syncpkg.WithRangeIntent(context.Background(), syncpkg.RangeIntent{ExactRead: true})
	if prefetchWholeForRequest(exact, ci, 0, 4*mib, 64*mib) {
		t.Fatal("ExactRead intent 必须关闭整块预取（只走段级 Range）")
	}
}

func TestRangeReadExact_RangeIntent(t *testing.T) {
	t.Parallel()
	promoted := syncpkg.WithRangeIntent(context.Background(), syncpkg.RangeIntent{PromoteCache: true})
	if rangeReadExact(promoted, 0, 256<<10, false) {
		t.Fatal("顺序提升（PromoteCache）必须关闭精确区间标记，允许 CFS Part 回填")
	}
	exact := syncpkg.WithRangeIntent(context.Background(), syncpkg.RangeIntent{ExactRead: true})
	if !rangeReadExact(exact, 0, 4<<20, true) {
		t.Fatal("请求级 ExactRead 即使大窗口/整块预取路径也必须精确标记")
	}
	if !rangeReadExact(context.Background(), 0, 256<<10, false) {
		t.Fatal("无 intent 的 256KiB 小窗口应沿用原有精确标记（零回归）")
	}
	if rangeReadExact(context.Background(), 0, 4<<20, false) {
		t.Fatal("无 intent 的 4MiB 窗口不应被精确标记（零回归）")
	}
}

// TestRangeIntentExact_SegmentOnlyNoChunkCache 锁定请求级精确读在 secretdata 的端到端效果：
// 2MiB 读（正常覆盖 4MiB 块的一半 ⇒ 会整块预取/内存缓存）带 ExactRead 时只取目标
// blocklet 段（底层字节远小于整块），且不写整块明文缓存。
func TestRangeIntentExact_SegmentOnlyNoChunkCache(t *testing.T) {
	t.Parallel()
	fs, inner, content := newCacheEnv(t, 0)
	before := inner.rangeBytes.Load()
	ctx := syncpkg.WithRangeIntent(context.Background(), syncpkg.RangeIntent{Offset: 0, Length: 2 << 20, ExactRead: true})
	rc, err := fs.OpenRangeRead(ctx, "big.bin", 0, 2<<20)
	if err != nil {
		t.Fatalf("OpenRangeRead: %v", err)
	}
	got, rerr := io.ReadAll(rc)
	_ = rc.Close()
	if rerr != nil {
		t.Fatalf("ReadAll: %v", rerr)
	}
	if !bytes.Equal(got, content[:2<<20]) {
		t.Fatalf("精确读内容不符: len=%d", len(got))
	}
	if delta := inner.rangeBytes.Load() - before; delta >= 3<<20 {
		t.Fatalf("ExactRead 不得整块预取/放大：底层读取字节=%d（4MiB 块应只读目标段约 2MiB）", delta)
	}
	fs.mu.RLock()
	e, ok := fs.index["big.bin"]
	fs.mu.RUnlock()
	if !ok || e.meta == nil || len(e.meta.Chunks) == 0 {
		t.Fatal("索引缺少 big.bin meta")
	}
	if _, cached := fs.blockCache.Get(fs.chunkPlainCacheKey(e, e.meta.Chunks[0])); cached {
		t.Fatal("ExactRead 不得写入整块明文缓存")
	}
}
