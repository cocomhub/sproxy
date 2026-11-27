// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

import (
	"context"
	"errors"
	"io/fs"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// verifyRemote 是一次 fake 远端 Stat 的应答形态（size/mtime/err）。
//
// mtime 是 UnixNano（与 sync.Entry.MTime 同口径）；err 为 fs.ErrNotExist 表示远端不存在。
type verifyRemote struct {
	size, mtime int64
	err         error
}

// recordingStat 返回一个记录调用次数的 fake Stat：每个 rel 按应答表返回，未登记的
// rel 视为「远端不存在」。调用次数经原子计数（worker 轮次在独立 goroutine 里执行）。
func recordingStat(t *testing.T, replies map[string]verifyRemote) (cache.StatFunc, *atomic.Int64) {
	t.Helper()
	var calls atomic.Int64
	return func(_ context.Context, rel string) (int64, int64, error) {
		calls.Add(1)
		r, ok := replies[rel]
		if !ok {
			return 0, 0, fs.ErrNotExist
		}
		return r.size, r.mtime, r.err
	}, &calls
}

// stampVerify 把条目的 LastVerifyAt 写进状态库（模拟「上一轮已核对过」）。
//
// LastVerifyAt 不参与记账，故直接经 Store.Put 改写不会破坏池的 accounted（大小不变）。
func stampVerify(t *testing.T, env evictEnv, ref cache.EntryRef, at int64) cache.Entry {
	t.Helper()
	rec, ok := env.store.Get(ref)
	if !ok {
		t.Fatalf("前置：条目 %s 必须存在", ref.LocalName())
	}
	rec.LastVerifyAt = at
	if err := env.store.Put(rec); err != nil {
		t.Fatalf("Put(%s): %v", ref.LocalName(), err)
	}
	return rec
}

// TestVerify_UnverifiedBecomesCleanWhenRemoteMatches 锁定核心收敛路径：重建产出的
// unverified 条目在与远端一致时升为 clean（此后才可被 LRU 淘汰）。
func TestVerify_UnverifiedBecomesCleanWhenRemoteMatches(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	ref := evictRef("o/user/a")
	storeUnverified(t, env.pool, ref, 5)
	rec, ok := env.store.Get(ref)
	if !ok {
		t.Fatal("前置：条目必须存在")
	}
	stat, calls := recordingStat(t, map[string]verifyRemote{rec.Path: {size: rec.Size, mtime: rec.MTime}})

	stats, err := env.pool.VerifyOnce(context.Background(), 10, stat)
	if err != nil {
		t.Fatalf("VerifyOnce: %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("远端 Stat 次数 = %d，期望 1", got)
	}
	if stats.Checked != 1 || stats.Promoted != 1 || stats.Removed != 0 || stats.Failed != 0 {
		t.Fatalf("stats = %+v，期望 1/1/0/0", stats)
	}
	got, ok := env.store.Get(ref)
	if !ok {
		t.Fatal("条目必须仍在")
	}
	if got.State != cache.StateClean {
		t.Fatalf("状态 = %q，期望 clean", got.State)
	}
	if got.LastVerifyAt == 0 {
		t.Fatal("升 clean 必须记录核对时间（LastVerifyAt）")
	}
	// 记账/删除复核依据不得被远端值覆盖：Size/Storage/MTime 保持记录原值。
	if got.Size != rec.Size || got.Storage != rec.Storage || got.MTime != rec.MTime {
		t.Fatalf("Size/Storage/MTime 被改写：%+v → %+v", rec, got)
	}
	mustFileExist(t, env.pool, ref)
}

// TestVerify_RemovesEntryWhenRemoteDiffersOrMissing 锁定删条目语义：远端大小不一致、
// 远端不存在、以及「上次核对之后远端又被改过」（mtime 晚于 LastVerifyAt）都必须清出，
// 且物理文件一并删除。
func TestVerify_RemovesEntryWhenRemoteDiffersOrMissing(t *testing.T) {
	t.Parallel()
	const lastVerify = int64(1_700_000_000) // Unix 秒
	cases := []struct {
		name  string
		setup func(t *testing.T, env evictEnv, ref cache.EntryRef) cache.Entry
		reply func(rec cache.Entry) verifyRemote
	}{
		{"远端大小不一致", func(_ *testing.T, env evictEnv, ref cache.EntryRef) cache.Entry {
			return stampVerify(t, env, ref, lastVerify)
		}, func(rec cache.Entry) verifyRemote { return verifyRemote{size: rec.Size + 1, mtime: rec.MTime} }},
		{"远端不存在", func(_ *testing.T, env evictEnv, ref cache.EntryRef) cache.Entry {
			return stampVerify(t, env, ref, lastVerify)
		}, func(cache.Entry) verifyRemote { return verifyRemote{err: fs.ErrNotExist} }},
		{"核对之后远端被修改（mtime 晚于 LastVerifyAt）", func(_ *testing.T, env evictEnv, ref cache.EntryRef) cache.Entry {
			return stampVerify(t, env, ref, lastVerify)
		}, func(rec cache.Entry) verifyRemote {
			return verifyRemote{size: rec.Size, mtime: (lastVerify + 60) * int64(time.Second)}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
			ref := evictRef("o/user/a")
			storeUnverified(t, env.pool, ref, 5)
			rec := tc.setup(t, env, ref)
			reply := tc.reply(rec)
			stat, _ := recordingStat(t, map[string]verifyRemote{rec.Path: reply})

			stats, err := env.pool.VerifyOnce(context.Background(), 10, stat)
			if err != nil {
				t.Fatalf("VerifyOnce: %v", err)
			}
			if stats.Removed != 1 || stats.Promoted != 0 {
				t.Fatalf("stats = %+v，期望 removed=1 promoted=0", stats)
			}
			mustNotRecorded(t, env, ref)
			mustFileGone(t, env.pool, ref)
		})
	}
}

// TestVerify_KeepsEntryWhenMTimeNotNewer 锁定 mtime 证据的方向：远端 mtime 早于上次
// 核对、或后端不报 mtime（0 = 未知）都不构成陈旧证据（size 一致即可）。
//
// 记录里的 Entry.MTime 是**本地副本落盘时刻**，与远端对象 mtime 无同源关系；若按「等值」
// 比对，第一次核对就会删掉全部读缓存条目。故只把「远端在上次核对之后被修改」当证据。
func TestVerify_KeepsEntryWhenMTimeNotNewer(t *testing.T) {
	t.Parallel()
	const lastVerify = int64(1_700_000_000)
	cases := []struct {
		name  string
		mtime func(rec cache.Entry) int64
	}{
		{"远端 mtime 更早", func(cache.Entry) int64 { return (lastVerify - 60) * int64(time.Second) }},
		{"远端不报 mtime", func(cache.Entry) int64 { return 0 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
			ref := evictRef("o/user/a")
			storeUnverified(t, env.pool, ref, 5)
			rec := stampVerify(t, env, ref, lastVerify)
			stat, _ := recordingStat(t, map[string]verifyRemote{rec.Path: {size: rec.Size, mtime: tc.mtime(rec)}})

			stats, err := env.pool.VerifyOnce(context.Background(), 10, stat)
			if err != nil {
				t.Fatalf("VerifyOnce: %v", err)
			}
			if stats.Removed != 0 || stats.Promoted != 1 {
				t.Fatalf("stats = %+v，期望 removed=0 promoted=1", stats)
			}
			mustExist(t, env.pool, ref)
		})
	}
}

// TestVerify_NeverPromotesLocalOnly 锁定 local_only 不参与核对：其数据尚未上传远端，
// 远端 Stat 既不能证明也不能否定它，故既不核对也不改状态。
func TestVerify_NeverPromotesLocalOnly(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	ref := evictRef("o/user/a")
	storeLocalOnly(t, env.pool, ref, 5)
	stat, calls := recordingStat(t, nil)

	stats, err := env.pool.VerifyOnce(context.Background(), 10, stat)
	if err != nil {
		t.Fatalf("VerifyOnce: %v", err)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("local_only 不得触发远端 Stat，got %d 次", got)
	}
	if stats.Checked != 0 || stats.Promoted != 0 || stats.Removed != 0 {
		t.Fatalf("stats = %+v，期望全零", stats)
	}
	e, ok := env.store.Get(ref)
	if !ok || e.State != cache.StateLocalOnly || e.LastVerifyAt != 0 {
		t.Fatalf("local_only 必须原样保留：%+v ok=%v", e, ok)
	}
}

// TestVerify_RespectsBudget 锁定每轮预算：budget 就是本轮**最多发起的远端 Stat 次数**。
func TestVerify_RespectsBudget(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	replies := make(map[string]verifyRemote, 5)
	for _, p := range []string{"o/user/a", "o/user/b", "o/user/c", "o/user/d", "o/user/e"} {
		ref := evictRef(p)
		storeUnverified(t, env.pool, ref, 1)
		rec, ok := env.store.Get(ref)
		if !ok {
			t.Fatalf("前置：条目 %s 必须存在", p)
		}
		replies[rec.Path] = verifyRemote{size: rec.Size, mtime: rec.MTime}
	}
	stat, calls := recordingStat(t, replies)

	stats, err := env.pool.VerifyOnce(context.Background(), 2, stat)
	if err != nil {
		t.Fatalf("VerifyOnce: %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("远端 Stat 次数 = %d，期望恰好 2（budget）", got)
	}
	if stats.Checked != 2 || stats.Promoted != 2 {
		t.Fatalf("stats = %+v，期望 checked=2 promoted=2", stats)
	}
	// 预算内条目的核对时间被刷新 ⇒ 下一轮优先核对未核对的其余条目（轮转）。
	promoted := 0
	for _, e := range env.store.Snapshot() {
		if e.LastVerifyAt != 0 {
			promoted++
		}
	}
	if promoted != 2 {
		t.Fatalf("本轮核对过的条目数 = %d，期望 2", promoted)
	}
}

// TestVerify_StatErrorKeepsEntry 锁定真错误处理：远端超时/权限等错误只计数，条目原样
// 保留（不降级、不删除、不升 clean）。
func TestVerify_StatErrorKeepsEntry(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	ref := evictRef("o/user/a")
	storeUnverified(t, env.pool, ref, 5)
	stat, _ := recordingStat(t, map[string]verifyRemote{ref.Path: {err: errors.New("远端超时")}})

	stats, err := env.pool.VerifyOnce(context.Background(), 10, stat)
	if err != nil {
		t.Fatalf("VerifyOnce 不应把单条远端错误上抛: %v", err)
	}
	if stats.Failed != 1 || stats.Removed != 0 || stats.Promoted != 0 {
		t.Fatalf("stats = %+v，期望 failed=1 且无升降级", stats)
	}
	e, ok := env.store.Get(ref)
	if !ok || e.State != cache.StateUnverified || e.LastVerifyAt != 0 {
		t.Fatalf("条目必须原样保留：%+v ok=%v", e, ok)
	}
	mustFileExist(t, env.pool, ref)
}

// TestVerify_RemovesWholeGroupWhenOneEntryStale 锁定成组语义：同一文件的完整条目与部分
// 条目共享同一远端对象，任一条目判定陈旧 ⇒ 整组清出（否则区间读会命中残留窗口）。
func TestVerify_RemovesWholeGroupWhenOneEntryStale(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	whole := evictRef("o/user/a")
	part := evictRef("o/user/a")
	part.Part = &cache.Part{Window: 0, Off: 0, End: 4 << 20}
	other := evictRef("o/user/b")
	storeUnverified(t, env.pool, whole, 4)
	storeUnverified(t, env.pool, part, 3)
	storeUnverified(t, env.pool, other, 2)
	rec, ok := env.store.Get(whole)
	if !ok {
		t.Fatal("前置：完整条目必须存在")
	}
	stat, _ := recordingStat(t, map[string]verifyRemote{
		rec.Path:   {size: rec.Size + 1, mtime: rec.MTime}, // 远端已变
		other.Path: {},                                     // 未登记 ⇒ fs.ErrNotExist
	})

	stats, err := env.pool.VerifyOnce(context.Background(), 10, stat)
	if err != nil {
		t.Fatalf("VerifyOnce: %v", err)
	}
	if stats.Removed != 3 {
		t.Fatalf("stats.Removed = %d，期望 3（组 2 条 + 远端缺失 1 条）", stats.Removed)
	}
	mustNotRecorded(t, env, whole)
	mustNotRecorded(t, env, part)
	mustFileGone(t, env.pool, whole)
	mustFileGone(t, env.pool, part)
	mustNotRecorded(t, env, other)
	mustFileGone(t, env.pool, other)
}

// TestVerify_ProtectedGroupSurvives 锁定成组保护：组内出现 local_only（尚未上传的数据）
// ⇒ 整组跳过，绝不因远端变化删掉尚待补传的本地数据。
func TestVerify_ProtectedGroupSurvives(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	whole := evictRef("o/user/a")
	part := evictRef("o/user/a")
	part.Part = &cache.Part{Window: 0, Off: 0, End: 4 << 20}
	storeLocalOnly(t, env.pool, whole, 4)
	storeUnverified(t, env.pool, part, 3)
	rec, ok := env.store.Get(part)
	if !ok {
		t.Fatal("前置：部分条目必须存在")
	}
	stat, _ := recordingStat(t, map[string]verifyRemote{rec.Path: {size: rec.Size + 1}})

	stats, err := env.pool.VerifyOnce(context.Background(), 10, stat)
	if err != nil {
		t.Fatalf("VerifyOnce: %v", err)
	}
	if stats.Removed != 0 {
		t.Fatalf("组内有 local_only ⇒ 不得删除任何条目，got %+v", stats)
	}
	mustRecorded(t, env, whole)
	mustRecorded(t, env, part)
	mustFileExist(t, env.pool, whole)
	mustFileExist(t, env.pool, part)
}

// TestVerify_PartWindowBytes 锁定部分条目的大小判据：部分条目只覆盖一个对齐窗口，故按
// 「远端大小截断到窗口后的应有字节数」比对（末窗口随远端文件尾截断）。
func TestVerify_PartWindowBytes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		part      cache.Part
		partBytes int64
		remote    int64
		wantKept  bool
	}{
		{"非末窗口大小匹配", cache.Part{Window: 1, Off: 1024, End: 2048}, 1024, 4096, true},
		{"末窗口按远端尾部截断匹配", cache.Part{Window: 3, Off: 3072, End: 4096}, 512, 3584, true},
		{"远端变短导致末窗口不足", cache.Part{Window: 3, Off: 3072, End: 4096}, 512, 3200, false},
		{"远端已短于窗口起点", cache.Part{Window: 1, Off: 1024, End: 2048}, 1024, 1024, false},
		{"非末窗口远端变长但窗口内容已不可信", cache.Part{Window: 0, Off: 0, End: 512}, 512, 4096, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
			ref := evictRef("o/user/a")
			ref.Part = &tc.part
			storeUnverified(t, env.pool, ref, tc.partBytes)
			stat, _ := recordingStat(t, map[string]verifyRemote{ref.Path: {size: tc.remote}})

			stats, err := env.pool.VerifyOnce(context.Background(), 10, stat)
			if err != nil {
				t.Fatalf("VerifyOnce: %v", err)
			}
			if tc.wantKept {
				if stats.Promoted != 1 || stats.Removed != 0 {
					t.Fatalf("stats = %+v，期望保留并升 clean", stats)
				}
				if e, ok := env.store.Get(ref); !ok || e.State != cache.StateClean {
					t.Fatalf("条目必须升 clean：%+v ok=%v", e, ok)
				}
				return
			}
			if stats.Removed != 1 {
				t.Fatalf("stats = %+v，期望清出", stats)
			}
			mustNotRecorded(t, env, ref)
			mustFileGone(t, env.pool, ref)
		})
	}
}

// TestVerify_ReleasesAccounting 锁定删除必须同步回填记账（与 EvictTo 同一路径）：否则
// 选盘器会把盘算得过满，缓存写永久失败。
func TestVerify_ReleasesAccounting(t *testing.T) {
	t.Parallel()
	const capBytes = int64(10)
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: capBytes}, cache.Config{})
	gone := evictRef("o/user/a")
	kept := evictRef("o/user/b")
	storeUnverified(t, env.pool, gone, 6)
	storeUnverified(t, env.pool, kept, 4)
	recGone, ok := env.store.Get(gone)
	if !ok {
		t.Fatal("前置：条目必须存在")
	}
	recKept, ok := env.store.Get(kept)
	if !ok {
		t.Fatal("前置：条目必须存在")
	}
	// 已用 10 ⇒ 任何正字节都放不下（余量为 0）。
	if err := env.pool.Reserve(1); !errors.Is(err, cache.ErrNoStorage) {
		t.Fatalf("前置：满盘 Reserve(1) 应失败，err=%v", err)
	}
	stat, _ := recordingStat(t, map[string]verifyRemote{
		recGone.Path: {size: recGone.Size + 1}, // 陈旧 ⇒ 删除
		recKept.Path: {size: recKept.Size},     // 一致 ⇒ 保留
	})
	if _, err := env.pool.VerifyOnce(context.Background(), 10, stat); err != nil {
		t.Fatalf("VerifyOnce: %v", err)
	}
	// 已用应为 4 ⇒ 6 字节可再分配、7 字节不可。
	if err := env.pool.Reserve(6); err != nil {
		t.Fatalf("删除后记账必须回填（Reserve(6) 应成功）: %v", err)
	}
	if err := env.pool.Reserve(7); !errors.Is(err, cache.ErrNoStorage) {
		t.Fatalf("删除后已用应为 4，Reserve(7) 应失败，err=%v", err)
	}
}

// TestVerify_ClosedPool 锁定关闭后不再核对（返回 ErrPoolClosed，不做任何远端调用）。
func TestVerify_ClosedPool(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	storeUnverified(t, env.pool, evictRef("o/user/a"), 1)
	if err := env.pool.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	stat, calls := recordingStat(t, nil)
	if _, err := env.pool.VerifyOnce(context.Background(), 10, stat); !errors.Is(err, cache.ErrPoolClosed) {
		t.Fatalf("VerifyOnce err = %v, want ErrPoolClosed", err)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("关闭后不得发起远端 Stat，got %d 次", got)
	}
}

// TestVerify_NilStatRejected 锁定缺远端回调时响亮失败（装配错误不得静默变成「永不核对」）。
func TestVerify_NilStatRejected(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	if _, err := env.pool.VerifyOnce(context.Background(), 10, nil); err == nil {
		t.Fatal("nil Stat 必须返回错误")
	}
}

// TestVerify_ContextCanceled 锁定 ctx 取消即结束本轮（返回 ctx.Err()，已完成的判定照常计数）。
func TestVerify_ContextCanceled(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	for _, p := range []string{"o/user/a", "o/user/b"} {
		storeUnverified(t, env.pool, evictRef(p), 1)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	stat, calls := recordingStat(t, nil)
	stats, err := env.pool.VerifyOnce(ctx, 10, stat)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if stats.Checked != 0 || calls.Load() != 0 {
		t.Fatalf("已取消的 ctx 不得发起远端调用：stats=%+v calls=%d", stats, calls.Load())
	}
}

// TestVerifyWorker_VerifiesThenStops 锁定后台 worker 生命周期：Start 立即执行一轮
// （同步由 Stop 的等待语义保证），Stop 返回后不再有远端调用；重复 Start/Stop 幂等。
func TestVerifyWorker_VerifiesThenStops(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	replies := make(map[string]verifyRemote, 2)
	for _, p := range []string{"o/user/a", "o/user/b"} {
		ref := evictRef(p)
		storeUnverified(t, env.pool, ref, 1)
		rec, ok := env.store.Get(ref)
		if !ok {
			t.Fatalf("前置：条目 %s 必须存在", p)
		}
		replies[rec.Path] = verifyRemote{size: rec.Size, mtime: rec.MTime}
	}
	stat, calls := recordingStat(t, replies)

	// budget=0 ⇒ 按条目数自动（24h 周期下每轮覆盖全部条目）。
	env.pool.StartVerify(context.Background(), 24*time.Hour, 0, stat)
	env.pool.StartVerify(context.Background(), 24*time.Hour, 0, stat) // 运行中重复 Start：空操作
	testutil.WaitFor(t, 5*time.Second, func() bool {
		for _, p := range []string{"o/user/a", "o/user/b"} {
			if e, ok := env.store.Get(evictRef(p)); !ok || e.State != cache.StateClean {
				return false
			}
		}
		return true
	}, "首轮必须把两条 unverified 条目核对为 clean")
	env.pool.StopVerify()
	env.pool.StopVerify() // 幂等

	if got := calls.Load(); got != int64(len(replies)) {
		t.Fatalf("首轮远端 Stat 次数 = %d，期望 %d", got, len(replies))
	}
	for _, p := range []string{"o/user/a", "o/user/b"} {
		e, ok := env.store.Get(evictRef(p))
		if !ok || e.State != cache.StateClean {
			t.Fatalf("条目 %s 必须已升 clean：%+v ok=%v", p, e, ok)
		}
	}
}

// TestVerifyWorker_StopWithoutStartAndNilStat 锁定未启动即 Stop、以及缺回调的 Start 都
// 为空操作（不 panic、不阻塞、不留后台 goroutine）。
func TestVerifyWorker_StopWithoutStartAndNilStat(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	env.pool.StopVerify()
	env.pool.StopVerify()
	storeUnverified(t, env.pool, evictRef("o/user/a"), 1)
	env.pool.StartVerify(context.Background(), time.Hour, 10, nil) // 缺回调 ⇒ 不启动
	env.pool.StopVerify()
	if e, ok := env.store.Get(evictRef("o/user/a")); !ok || e.State != cache.StateUnverified {
		t.Fatalf("未提供回调时不得改动条目：%+v ok=%v", e, ok)
	}
}

// TestVerifyWorker_ContextCancelStops 锁定 ctx 取消即退出（无需 Stop），Stop 仍幂等。
func TestVerifyWorker_ContextCancelStops(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	ref := evictRef("o/user/a")
	storeUnverified(t, env.pool, ref, 1)
	rec, ok := env.store.Get(ref)
	if !ok {
		t.Fatal("前置：条目必须存在")
	}
	stat, _ := recordingStat(t, map[string]verifyRemote{rec.Path: {size: rec.Size, mtime: rec.MTime}})
	ctx, cancel := context.WithCancel(context.Background())
	env.pool.StartVerify(ctx, time.Hour, 10, stat)
	mustBecomeClean := func() bool {
		e, ok := env.store.Get(ref)
		return ok && e.State == cache.StateClean
	}
	testutil.WaitFor(t, 5*time.Second, mustBecomeClean, "worker 首轮必须完成核对")
	cancel()
	env.pool.StopVerify()
}

// TestVerify_PinnedGroupSkips 锁定 pin 保护：被读者 pin 的组长本轮不核对（既不删也不升），
// Unpin 后下一轮照常收敛（与淘汰的 pin 语义一致，避免删掉正在被读的物理文件）。
func TestVerify_PinnedGroupSkips(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	ref := evictRef("o/user/a")
	storeUnverified(t, env.pool, ref, 4)
	rec, ok := env.store.Get(ref)
	if !ok {
		t.Fatal("前置：条目必须存在")
	}
	stat, calls := recordingStat(t, map[string]verifyRemote{rec.Path: {size: rec.Size + 1}})

	env.pool.Pin(ref)
	stats, err := env.pool.VerifyOnce(context.Background(), 10, stat)
	if err != nil {
		t.Fatalf("VerifyOnce: %v", err)
	}
	if calls.Load() != 0 || stats.Checked != 0 {
		t.Fatalf("pin 中的组不得核对：calls=%d stats=%+v", calls.Load(), stats)
	}
	mustRecorded(t, env, ref)

	env.pool.Unpin(ref)
	if _, err := env.pool.VerifyOnce(context.Background(), 10, stat); err != nil {
		t.Fatalf("VerifyOnce: %v", err)
	}
	mustNotRecorded(t, env, ref)
	mustFileGone(t, env.pool, ref)
}
