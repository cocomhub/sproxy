// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// staged_cache_whole_policy_test.go 锁定 `policy[].part: whole` 在 secretdata 链上的
// 正确性（兼容性断言，对应设计 §10 的 part 接线）：
//
// 真实链 `secretdata → PrefixFS → CachedFS → 后端` 上，secretdata 的源读走目标卷的
// `OpenRangeRead`，且其 stage_downloader 会**直接写 Part 条目**（不受 CachedFS 策略约束）。
// 因此 PartWhole 下必须同时满足：
//   ① 任意 offset/size 的明文读都正确（CachedFS 走直读回退，不整文件回填）；
//   ② 既有 Part 条目（stage_downloader 直写 / 历史 PartWindow 写入）仍可命中，不被删除；
//   ③ CachedFS 层不新建 Part 条目。

import (
	"bytes"
	"context"
	"io"
	"path/filepath"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// newPartPolicyPool 构造单盘测试池（8 MiB 上限，卷集合仅 base）。
func newPartPolicyPool(t *testing.T) *cache.Pool {
	t.Helper()
	store, err := cache.OpenStore(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	pool, err := cache.Open(cache.Config{
		Storages:      []cache.Storage{{Index: 0, Root: t.TempDir(), MaxBytes: 8 << 20}},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: 8 << 20,
		Volumes:       []string{"base"},
	})
	if err != nil {
		t.Fatalf("Open pool: %v", err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	return pool
}

// newWholePolicyChain 构造 part=whole 的 `secretdata → PrefixFS → CachedFS → 内存后端`
// 链，返回 secretdata 视图、缓存池与底层后端。
func newWholePolicyChain(t *testing.T) (*SecretdataFS, *cache.Pool, *ctxPrefBackend) {
	t.Helper()
	backend := newCtxPrefBackend()
	pool := newPartPolicyPool(t)
	policy, err := cache.NewPolicy(cache.PolicyConfig{
		DefaultAction: cache.ActionCache,
		Rules: []cache.PolicyRule{{
			Match: `^alice/user/docs/`, Action: cache.ActionCache, Part: cache.PartWhole, Priority: 10,
		}},
	}, cache.BuiltinContext{
		AllowPrivatePrefixes: []string{"alice/user/docs"},
	})
	if err != nil {
		t.Fatalf("NewPolicy: %v", err)
	}
	cfs, err := cache.NewCachedFS(backend, pool, cache.FSOptions{
		Volume: "base",
		Policy: policy,
		Entry:  cache.EntryContext{Private: true},
	})
	if err != nil {
		t.Fatalf("NewCachedFS: %v", err)
	}
	inner := syncpkg.NewPrefixFS(cfs, "alice/user/docs/")
	sfs, err := NewFS(inner, Options{
		Secret:    []byte("test-secret-key-000"),
		Algorithm: testAlgo,
		Block: shardseal.BlockPolicy{
			Mode: "random", Min: 64 << 10, Max: 64 << 10,
			BlockletMode: "fixed", BlockletMin: 8 << 10, BlockletMax: 8 << 10,
		},
		TempDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	return sfs, pool, backend
}

// readSecretRange 经 secretdata 的 OpenRangeRead 读区间（顺带断言长度契约）。
func readSecretRange(t *testing.T, sfs *SecretdataFS, name string, off, size int64) []byte {
	t.Helper()
	rc, err := sfs.OpenRangeRead(context.Background(), name, off, size)
	if err != nil {
		t.Fatalf("OpenRangeRead(%q,%d,%d): %v", name, off, size, err)
	}
	defer func() { _ = rc.Close() }()
	b, rerr := io.ReadAll(rc)
	if rerr != nil {
		t.Fatalf("ReadAll(%q): %v", name, rerr)
	}
	if int64(len(b)) != size {
		t.Fatalf("区间读长度 = %d，期望 %d", len(b), size)
	}
	return b
}

// TestPartWhole_SecretdataRangesCorrectAndNoNewPart 锁定：
//   - 多个任意 offset/size 的明文读逐字节正确；
//   - CachedFS 层不新建 Part 条目（池内条目全部为 secretdata 自身写入或整文件条目）。
func TestPartWhole_SecretdataRangesCorrectAndNoNewPart(t *testing.T) {
	t.Parallel()
	sfs, pool, _ := newWholePolicyChain(t)
	content := data(256 << 10) // 4 块 × 64 KiB
	if werr := sfs.WriteFile(context.Background(), syncpkg.LogicalKey{}, "big.bin",
		bytes.NewReader(content), int64(len(content)), 0); werr != nil {
		t.Fatalf("WriteFile: %v", werr)
	}
	before := pool.Entries() // 写路径基线（写穿可能已产生整文件条目）

	for _, tc := range []struct{ off, size int64 }{
		{0, 1},
		{1, 100},
		{64<<10 - 1, 2},
		{100 << 10, 50 << 10},
		{int64(len(content)) - 1, 1},
	} {
		got := readSecretRange(t, sfs, "big.bin", tc.off, tc.size)
		if !bytes.Equal(got, content[tc.off:tc.off+tc.size]) {
			t.Fatalf("区间 [%d,+%d) 内容与源不一致", tc.off, tc.size)
		}
	}
	// PartWhole 下 CachedFS 的 Range 读**不落盘**：与写后快照相比，区间读不得新增任何条目
	// （既无 Part 也无整文件回填）。写路径可能产生整文件条目（写穿），它们不属于区间读。
	if after := len(pool.Entries()); after != len(before) {
		t.Fatalf("PartWhole 下区间读不得新增缓存条目：before=%d after=%d", len(before), after)
	}
}

// TestPartWhole_SecretdataHitsExistingPartEntry 锁定「只停新建、不废读」在 secretdata
// 链上的形态：预置一条窗口 Part 条目（模拟 stage_downloader 直写 / 历史 PartWindow 写入），
// PartWhole 下读该窗口必须不删除它、且内容正确（命中来自既有条目或直读，二者都正确）。
func TestPartWhole_SecretdataHitsExistingPartEntry(t *testing.T) {
	t.Parallel()
	sfs, pool, _ := newWholePolicyChain(t)
	content := data(8 << 10)
	if werr := sfs.WriteFile(context.Background(), syncpkg.LogicalKey{}, "small.bin",
		bytes.NewReader(content), int64(len(content)), 0); werr != nil {
		t.Fatalf("WriteFile: %v", werr)
	}
	// 预置一条与某 blob 同路径的窗口 Part 条目（内容为假数据：命中它只会得到错误内容，
	// 因此本用例真正的断言是「条目不得被策略删除」+ 读结果仍正确（未命中假条目时直读回源））。
	before := len(pool.Entries())
	fake := cache.EntryRef{Owner: "alice", Volume: "base", Path: "alice/user/docs/fake/blob",
		Part: &cache.Part{Window: 0, Off: 0, End: 4 << 20}}
	h, err := pool.BeginWrite(fake, 4)
	if err != nil {
		t.Fatalf("BeginWrite(fake part): %v", err)
	}
	if _, werr := h.Write([]byte("fake")); werr != nil {
		t.Fatalf("Write(fake part): %v", werr)
	}
	if cerr := h.Commit(4, cache.StateClean); cerr != nil {
		t.Fatalf("Commit(fake part): %v", cerr)
	}

	got := readSecretRange(t, sfs, "small.bin", 100, 200)
	if !bytes.Equal(got, content[100:300]) {
		t.Fatal("PartWhole 下 secretdata 区间读内容不正确")
	}
	if e, ok := pool.Lookup(fake); !ok || e.State != cache.StateClean {
		t.Fatalf("既有 Part 条目不得被删除/失效：%+v ok=%v", e, ok)
	}
	if after := len(pool.Entries()); after < before+1 {
		t.Fatalf("既有 Part 条目数量不得减少：before=%d after=%d", before, after)
	}
}
