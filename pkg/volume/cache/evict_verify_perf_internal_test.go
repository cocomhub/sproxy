// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

// evict_verify_perf_internal_test.go 锁定 P0-2/P1-3 的**结构性**性能约束：
//
//   - 淘汰/核对/失效不在池锁内做全表 Snapshot（克隆 + 排序），改用不排序的 Range 与
//     按盘/按文件派生索引；用 Store 的快照调用计数做确定性断言（不依赖计时）。
//   - 核对单候选的成本与总条目数解耦：候选随带组内容，锁内按组索引取数。
//
// 计时证据见 perf_internal_test.go 的 BenchmarkEvict200k 与
// BenchmarkVerifyCandidateGroup20k/40k。

import (
	"context"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/testutil"
)

// perfSeed 往池里写入 n 条 clean 条目 + 一条目标文件（o/user/target）。
func perfSeed(tb testing.TB, p *Pool, n int) verifyTarget {
	tb.Helper()
	for i := range n {
		e := Entry{Owner: "o", Volume: "v", Path: "o/user/file-" + strconv.Itoa(i),
			Size: 5, State: StateClean, Storage: 0, AccessAt: int64(i)}
		if cerr := p.Commit(e); cerr != nil {
			tb.Fatalf("Commit(%d): %v", i, cerr)
		}
	}
	// 目标条目为 unverified：核对一致时应升 clean（promoted=1）。
	target := Entry{Owner: "o", Volume: "v", Path: "o/user/target",
		Size: 5, State: StateUnverified, Storage: 0, AccessAt: 1}
	if cerr := p.Commit(target); cerr != nil {
		tb.Fatalf("Commit(target): %v", cerr)
	}
	return verifyTarget{entry: target, remoteRel: target.Path}
}

// newPerfPool 构造单盘缓存池（关闭后台 flusher，测试自己驱动轮次）。
func newPerfPool(tb testing.TB, n int) (*Pool, *Store, verifyTarget) {
	tb.Helper()
	base := tb.TempDir()
	store, err := OpenStore(filepath.Join(base, "state.json"))
	if err != nil {
		tb.Fatalf("OpenStore: %v", err)
	}
	p, err := Open(Config{
		Storages:      []Storage{{Index: 0, Root: filepath.Join(base, "disk"), MaxBytes: 1 << 40}},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: 1 << 20,
		Volumes:       []string{"v"},
	})
	if err != nil {
		tb.Fatalf("Open: %v", err)
	}
	p.StopFlusher()
	tb.Cleanup(func() { _ = p.Close() })
	return p, store, perfSeed(tb, p, n)
}

// seedForBench 是基准用的条目写入（不经 t.Fatalf 之外的测试机关）。
func seedForBench(b *testing.B, p *Pool, n int) {
	b.Helper()
	for i := range n {
		e := Entry{Owner: "o", Volume: "v", Path: "o/user/file-" + strconv.Itoa(i),
			Size: 1, State: StateClean, Storage: 0, AccessAt: int64(i)}
		if cerr := p.Commit(e); cerr != nil {
			b.Fatalf("Commit(%d): %v", i, cerr)
		}
	}
}

// TestEvict_DoesNotSnapshotWholeStore 锁定淘汰不在池锁内做全表快照。
func TestEvict_DoesNotSnapshotWholeStore(t *testing.T) {
	t.Parallel()
	p, store, _ := newPerfPool(t, 200)
	before := store.Metrics().SnapshotCalls
	if _, err := p.EvictTo(0); err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	if got := store.Metrics().SnapshotCalls; got != before {
		t.Fatalf("淘汰不得调用全表 Snapshot：%d → %d", before, got)
	}
}

// TestVerifyCandidate_DoesNotSnapshotWholeStore 锁定核对候选/单候选处理不从全表快照取组。
func TestVerifyCandidate_DoesNotSnapshotWholeStore(t *testing.T) {
	t.Parallel()
	p, store, _ := newPerfPool(t, 200)
	before := store.Metrics().SnapshotCalls
	stat := func(context.Context, EntryRef) (int64, int64, error) { return 5, 0, nil }
	if _, err := p.VerifyOnce(context.Background(), 8, stat); err != nil {
		t.Fatalf("VerifyOnce: %v", err)
	}
	if got := store.Metrics().SnapshotCalls; got != before {
		t.Fatalf("核对不得按候选调用全表 Snapshot：%d → %d", before, got)
	}
}

// TestVerifyCandidate_GroupCostIndependentOfN 用「快照调用为 0」+ 组条目数做结构性断言：
// 单候选只触达本组条目。计时对照由 BenchmarkVerifyCandidateGroup20k/40k 给出。
func TestVerifyCandidate_GroupCostIndependentOfN(t *testing.T) {
	t.Parallel()
	p, store, target := newPerfPool(t, 500)
	before := store.Metrics().SnapshotCalls
	stat := func(context.Context, EntryRef) (int64, int64, error) { return 5, 0, nil }
	res := p.verifyCandidate(context.Background(), target, stat)
	if res.promoted != 1 {
		t.Fatalf("组一致时应升 clean 1 条：%+v", res)
	}
	if got := store.Metrics().SnapshotCalls; got != before {
		t.Fatalf("单候选不得全表快照：%d → %d", before, got)
	}
	if got := len(store.KeysForFile("o", "v", "o/user/target")); got != 1 {
		t.Fatalf("目标组大小 = %d, want 1", got)
	}
}

// BenchmarkVerifyCandidateGroup20k / Group40k 对比单候选成本与总条目数的关系：
// 组内容随候选带出后，两者应处于同一量级（不再随 N 线性增长）。
func BenchmarkVerifyCandidateGroup20k(b *testing.B) { benchmarkVerifyCandidate(b, 20_000) }
func BenchmarkVerifyCandidateGroup40k(b *testing.B) { benchmarkVerifyCandidate(b, 40_000) }

func benchmarkVerifyCandidate(b *testing.B, n int) {
	b.Helper()
	p, _, _ := newPerfPool(b, n)
	stat := func(context.Context, EntryRef) (int64, int64, error) { return 5, 0, nil }
	ref, ok := p.store.Get(EntryRef{Owner: "o", Volume: "v", Path: "o/user/target"})
	if !ok {
		b.Fatal("目标条目缺失")
	}
	target := verifyTarget{entry: ref, remoteRel: ref.Path}
	ctx := context.Background()
	b.ResetTimer()
	for range b.N {
		_ = p.verifyCandidate(ctx, target, stat)
	}
}

// BenchmarkEvictPerStorage200k 测「按盘分片候选」的一轮单盘淘汰（20 万条目）。
func BenchmarkEvictPerStorage200k(b *testing.B) {
	const n = 200_000
	p, _, _ := newPerfPool(b, 0)
	for range b.N {
		b.StopTimer()
		seedForBench(b, p, n)
		b.StartTimer()
		res, eerr := p.evictTo(0, 0)
		if eerr != nil {
			b.Fatalf("evictTo: %v", eerr)
		}
		if res.Entries != n {
			b.Fatalf("evicted entries=%d, want %d", res.Entries, n)
		}
	}
}

// TestEvict_HitReadLatencyBounded 锁定 P0-2 的**用户可见**目标：淘汰期间的单次读路径
// （Lookup：状态库读锁 + 盘根 Lstat）不得被整轮淘汰阻塞。
//
// 旧实现把「全表快照（克隆 + 排序）+ 全部摘除」放在同一个 p.mu 临界区，实测 200k 条目时
// 命中读峰值从 531µs 涨到 725ms。现在只有每组摘除时短暂持锁，单次读的峰值应与「组大小」
// 同量级。断言用宽松上界（race/负载机器安全），实测值由日志侧观察。
func TestEvict_HitReadLatencyBounded(t *testing.T) {
	// 该用例要落真实物理文件（数千个）以走完整 Lookup 路径；串行避免并行加剧磁盘抖动。
	// sproxy:serial: 需要真实落盘数千个缓存文件，属 IO 密集回归证据
	p, _, target := newPerfPool(t, 0)
	const entries = 2000
	for i := range entries {
		ref := EntryRef{Owner: "o", Volume: "v", Path: "o/user/hit-" + strconv.Itoa(i)}
		writeInternalClean(t, p, ref, "x")
	}
	hot := EntryRef{Owner: "o", Volume: "v", Path: "o/user/hit-0"}
	_ = target

	var (
		wg    sync.WaitGroup
		maxNS int64
		stop  = make(chan struct{})
		ready = make(chan struct{})
	)
	wg.Go(func() {
		close(ready)
		for {
			select {
			case <-stop:
				return
			default:
			}
			start := time.Now()
			_, _ = p.Lookup(hot)
			if d := time.Since(start).Nanoseconds(); d > maxNS {
				maxNS = d
			}
		}
	})
	select {
	case <-ready:
	case <-time.After(testutil.ScaleTimeout(5 * time.Second)):
		t.Fatal("读者 goroutine 未在限期内启动")
	}
	if _, err := p.EvictTo(0); err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	close(stop)
	wg.Wait()

	// 阈值用 testutil.ScaleTimeout：`-race` 构建下放宽（实测 2 核 windows runner + race 把
	// 2000 条目的真实落盘读路径峰值从 ~30ms 抬到 270ms）。这仍是**有界**断言——
	// 若锁内退回全表工作（旧实现 725ms），放大 4× 后（1s）依然会红。
	const bound = 250 * time.Millisecond
	if limit := testutil.ScaleTimeout(bound); time.Duration(maxNS) > limit {
		t.Fatalf("淘汰期间单次读路径峰值 %v 超过 %v（说明锁内仍有全表工作）", time.Duration(maxNS), limit)
	}
	t.Logf("淘汰期间单次读路径峰值 %v", time.Duration(maxNS))
}
