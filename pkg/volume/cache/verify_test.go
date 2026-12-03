// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

import (
	"context"
	"errors"
	"io/fs"
	"sync"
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

// recordingStat 返回一个记录调用次数的 fake Stat：每个 ref.Path 按应答表返回，未登记的
// 路径视为「远端不存在」。调用次数经原子计数（worker 轮次在独立 goroutine 里执行）。
func recordingStat(t *testing.T, replies map[string]verifyRemote) (cache.StatFunc, *atomic.Int64) {
	t.Helper()
	var calls atomic.Int64
	return func(_ context.Context, ref cache.EntryRef) (int64, int64, error) {
		calls.Add(1)
		r, ok := replies[ref.Path]
		if !ok {
			return 0, 0, fs.ErrNotExist
		}
		return r.size, r.mtime, r.err
	}, &calls
}

// stampVerify 把条目的核对水位写进状态库（模拟「上一轮已核对过」）：lastVerifyAt 是轮转用的
// 核对时间（Unix 秒），remoteMTime 是上次记录的**远端 mtime 基线**（UnixNano，0 = 尚无基线）。
//
// 这两个字段都不参与记账，故直接经 Store.Put 改写不会破坏池的 accounted（大小不变）。
func stampVerify(t *testing.T, env evictEnv, ref cache.EntryRef, lastVerifyAt, remoteMTime int64) cache.Entry {
	t.Helper()
	rec, ok := env.store.Get(ref)
	if !ok {
		t.Fatalf("前置：条目 %s 必须存在", ref.LocalName())
	}
	rec.LastVerifyAt = lastVerifyAt
	rec.RemoteMTime = remoteMTime
	if err := env.store.Put(rec); err != nil {
		t.Fatalf("Put(%s): %v", ref.LocalName(), err)
	}
	return rec
}

// verifyRemoteMTime 是测试里模拟的远端对象 mtime（UnixNano）。
const verifyRemoteMTime = int64(1_700_000_000) * int64(time.Second)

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
	if got.RemoteMTime != rec.MTime {
		t.Fatalf("首轮核对必须把远端 mtime 记为基线：RemoteMTime = %d，期望 %d", got.RemoteMTime, rec.MTime)
	}
	// 记账/删除复核依据不得被远端值覆盖：Size/Storage/MTime 保持记录原值。
	if got.Size != rec.Size || got.Storage != rec.Storage || got.MTime != rec.MTime {
		t.Fatalf("Size/Storage/MTime 被改写：%+v → %+v", rec, got)
	}
	mustFileExist(t, env.pool, ref)
}

// TestVerify_RemovesEntryWhenRemoteDiffersOrMissing 锁定删条目语义：远端大小不一致、
// 远端不存在（非重建保护对象）、以及「远端 mtime 偏离基线」（同尺寸覆盖）都必须清出，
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
			return stampVerify(t, env, ref, lastVerify, verifyRemoteMTime)
		}, func(rec cache.Entry) verifyRemote {
			return verifyRemote{size: rec.Size + 1, mtime: verifyRemoteMTime}
		}},
		{"远端不存在（非重建条目）", func(_ *testing.T, env evictEnv, ref cache.EntryRef) cache.Entry {
			return stampVerify(t, env, ref, lastVerify, verifyRemoteMTime)
		}, func(cache.Entry) verifyRemote { return verifyRemote{err: fs.ErrNotExist} }},
		{"同尺寸覆盖：远端 mtime 偏离基线", func(_ *testing.T, env evictEnv, ref cache.EntryRef) cache.Entry {
			return stampVerify(t, env, ref, lastVerify, verifyRemoteMTime)
		}, func(rec cache.Entry) verifyRemote {
			return verifyRemote{size: rec.Size, mtime: verifyRemoteMTime + int64(time.Second)}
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

			stats := verifyRoundsAsNeeded(t, env.pool, stat, reply.err)
			if stats.Removed != 1 || stats.Promoted != 0 || stats.Preserved != 0 {
				t.Fatalf("stats = %+v，期望 removed=1 promoted=0 preserved=0", stats)
			}
			mustNotRecorded(t, env, ref)
			mustFileGone(t, env.pool, ref)
		})
	}
}

// TestVerify_RemoteBaselineAcrossRounds 锁定两轮语义：**首轮只记录远端基线**（即便远端 mtime
// 与本地副本的落盘时刻毫无关系也不删），次轮「同尺寸但 mtime 偏离基线」才判定陈旧。
func TestVerify_RemoteBaselineAcrossRounds(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	ref := evictRef("o/user/a")
	storeUnverified(t, env.pool, ref, 5)
	rec, ok := env.store.Get(ref)
	if !ok {
		t.Fatal("前置：条目必须存在")
	}
	remoteMTime := rec.MTime + 7*int64(time.Second) // 与本地落盘时刻刻意不同源
	first, _ := recordingStat(t, map[string]verifyRemote{rec.Path: {size: rec.Size, mtime: remoteMTime}})
	if _, err := env.pool.VerifyOnce(context.Background(), 10, first); err != nil {
		t.Fatalf("首轮 VerifyOnce: %v", err)
	}
	afterFirst, ok := env.store.Get(ref)
	if !ok || afterFirst.State != cache.StateClean {
		t.Fatalf("首轮应与远端一致 ⇒ clean：%+v ok=%v", afterFirst, ok)
	}
	if afterFirst.RemoteMTime != remoteMTime {
		t.Fatalf("首轮必须记录远端基线：RemoteMTime = %d，期望 %d", afterFirst.RemoteMTime, remoteMTime)
	}

	// 次轮：同尺寸、mtime 相同 ⇒ 保留；mtime 偏离 ⇒ 清出。
	same, _ := recordingStat(t, map[string]verifyRemote{rec.Path: {size: rec.Size, mtime: remoteMTime}})
	stats, err := env.pool.VerifyOnce(context.Background(), 10, same)
	if err != nil {
		t.Fatalf("次轮 VerifyOnce: %v", err)
	}
	if stats.Removed != 0 {
		t.Fatalf("基线未变不得删除：%+v", stats)
	}
	changed, _ := recordingStat(t, map[string]verifyRemote{rec.Path: {size: rec.Size, mtime: remoteMTime + int64(time.Second)}})
	// 陈旧需两轮佐证（2026-12-01）：首轮只计数（保留），第二轮才清出。
	for i := range 2 {
		stats, err = env.pool.VerifyOnce(context.Background(), 10, changed)
		if err != nil {
			t.Fatalf("VerifyOnce(changed %d): %v", i, err)
		}
		if i == 0 && stats.Removed != 0 {
			t.Fatalf("首轮判陈旧不得删（需两轮佐证）：%+v", stats)
		}
	}
	if stats.Removed != 1 {
		t.Fatalf("同尺寸覆盖（mtime 偏离基线）连续两轮后必须清出：%+v", stats)
	}
	mustFileGone(t, env.pool, ref)
}

// TestVerify_KeepsEntryWhenNoRemoteBaseline 锁定 mtime 证据的**方向**：远端不报 mtime
// （0）或尚无远端基线时，mtime 不构成陈旧证据（size 一致即保留并记录基线）。
//
// 记录里的 Entry.MTime 是**本地副本落盘时刻**，与远端对象 mtime 无同源关系；若按等值比对，
// 第一次核对就会删掉全部读缓存条目。
func TestVerify_KeepsEntryWhenNoRemoteBaseline(t *testing.T) {
	t.Parallel()
	const lastVerify = int64(1_700_000_000)
	cases := []struct {
		name     string
		baseline int64
		mtime    int64
	}{
		{"尚无远端基线（首轮不复用本地时刻）", 0, verifyRemoteMTime},
		{"远端不报 mtime", verifyRemoteMTime, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
			ref := evictRef("o/user/a")
			storeUnverified(t, env.pool, ref, 5)
			rec := stampVerify(t, env, ref, lastVerify, tc.baseline)
			stat, _ := recordingStat(t, map[string]verifyRemote{rec.Path: {size: rec.Size, mtime: tc.mtime}})

			stats, err := env.pool.VerifyOnce(context.Background(), 10, stat)
			if err != nil {
				t.Fatalf("VerifyOnce: %v", err)
			}
			if stats.Removed != 0 || stats.Promoted != 1 {
				t.Fatalf("stats = %+v，期望 removed=0（mtime 不作证据）promoted=1", stats)
			}
			mustExist(t, env.pool, ref)
		})
	}
}

// TestVerify_NeverPromotesAwaitingUpload 锁定 awaiting_upload 不参与核对：其数据尚未上传远端，
// 远端 Stat 既不能证明也不能否定它，故既不核对也不改状态。
func TestVerify_NeverPromotesAwaitingUpload(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	ref := evictRef("o/user/a")
	storeAwaitingUpload(t, env.pool, ref, 5)
	stat, calls := recordingStat(t, nil)

	stats, err := env.pool.VerifyOnce(context.Background(), 10, stat)
	if err != nil {
		t.Fatalf("VerifyOnce: %v", err)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("awaiting_upload 不得触发远端 Stat，got %d 次", got)
	}
	if stats.Checked != 0 || stats.Promoted != 0 || stats.Removed != 0 {
		t.Fatalf("stats = %+v，期望全零", stats)
	}
	e, ok := env.store.Get(ref)
	if !ok || e.State != cache.StateAwaitingUpload || e.LastVerifyAt != 0 {
		t.Fatalf("awaiting_upload 必须原样保留：%+v ok=%v", e, ok)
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
	// 预算内条目的核对时间被刷新、并记录远端 mtime 基线 ⇒ 下一轮优先核对未核对的其余条目
	// （LastVerifyAt 只用于轮转，不参与新鲜度判定）。
	verified := 0
	for _, e := range env.store.Snapshot() {
		if e.LastVerifyAt != 0 && e.RemoteMTime != 0 {
			verified++
		}
	}
	if verified != 2 {
		t.Fatalf("本轮核对过的条目数 = %d，期望 2（同时记录 LastVerifyAt 与远端基线）", verified)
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
		rec.Path:   {size: rec.Size + 1, mtime: verifyRemoteMTime}, // 远端已变
		other.Path: {},                                             // 未登记 ⇒ fs.ErrNotExist
	})

	// 两类否定结论都需两轮佐证：首轮只计数（两条都保留），第二轮才整组清出。
	if first, ferr := env.pool.VerifyOnce(context.Background(), 10, stat); ferr != nil {
		t.Fatalf("VerifyOnce(1): %v", ferr)
	} else if first.Removed != 0 {
		t.Fatalf("首轮不得删除（需两轮佐证）：%+v", first)
	}
	stats, err := env.pool.VerifyOnce(context.Background(), 10, stat)
	if err != nil {
		t.Fatalf("VerifyOnce(2): %v", err)
	}
	if stats.Removed != 3 || stats.Preserved != 0 {
		t.Fatalf("stats = %+v，期望 removed=3（组 2 条 + 远端缺失 1 条）、preserved=0", stats)
	}
	mustNotRecorded(t, env, whole)
	mustNotRecorded(t, env, part)
	mustFileGone(t, env.pool, whole)
	mustFileGone(t, env.pool, part)
	mustNotRecorded(t, env, other)
	mustFileGone(t, env.pool, other)
}

// TestVerify_RemoteMissingSalvagesRebuiltWholeEntry 锁定设计 §7 的数据保护：**重建产出**且
// 从未核对过的完整条目在远端不存在时改写为 awaiting_upload（它是唯一本地副本，可能是写成功、
// 上传失败的数据），而不是删除；窗口碎片（Part!=nil）与已核对过/非重建条目仍照删。
func TestVerify_RemoteMissingSalvagesRebuiltWholeEntry(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		entry     cache.Entry
		wantLocal bool
	}{
		{"重建完整条目 ⇒ 转 awaiting_upload", cache.Entry{Owner: "o", Volume: "v", Path: "o/user/a",
			Size: 4, State: cache.StateUnverified, Storage: 0, Rebuilt: true}, true},
		{"重建部分条目（窗口碎片不可补传）⇒ 删除", cache.Entry{Owner: "o", Volume: "v", Path: "o/user/a",
			Part: &cache.Part{Window: 0, Off: 0, End: 4 << 20}, Size: 4, State: cache.StateUnverified,
			Storage: 0, Rebuilt: true}, false},
		{"重建但已核对过 ⇒ 删除", cache.Entry{Owner: "o", Volume: "v", Path: "o/user/a",
			Size: 4, State: cache.StateClean, Storage: 0, Rebuilt: true, LastVerifyAt: 1_700_000_000}, false},
		{"非重建的普通缓存 ⇒ 删除", cache.Entry{Owner: "o", Volume: "v", Path: "o/user/a",
			Size: 4, State: cache.StateUnverified, Storage: 0}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
			// 物理文件必须真实存在（Lookup/删除都要探测它）。
			writePlainFile(t, env.pool.Root(0), tc.entry.Volume+"/"+tc.entry.Path, int(tc.entry.Size))
			if err := env.pool.Commit(tc.entry); err != nil {
				t.Fatalf("Commit: %v", err)
			}
			ref := evictRef(tc.entry.Path)
			ref.Part = tc.entry.Part
			stat, _ := recordingStat(t, nil) // 未登记 ⇒ fs.ErrNotExist

			stats := verifyRoundsAsNeeded(t, env.pool, stat, fs.ErrNotExist)
			e, ok := env.store.Get(ref)
			if tc.wantLocal {
				if stats.Preserved != 1 || stats.Removed != 0 {
					t.Fatalf("stats = %+v，期望 preserved=1 removed=0", stats)
				}
				if !ok || e.State != cache.StateAwaitingUpload {
					t.Fatalf("重建条目必须转为 awaiting_upload：%+v ok=%v", e, ok)
				}
				mustFileExist(t, env.pool, ref) // 唯一本地副本必须保留
				return
			}
			if stats.Removed != 1 || stats.Preserved != 0 {
				t.Fatalf("stats = %+v，期望 removed=1 preserved=0", stats)
			}
			if ok {
				t.Fatalf("条目必须被清出，got %+v", e)
			}
			mustFileGone(t, env.pool, ref)
		})
	}
}

// TestVerify_NegativeRemoteSizeKeepsEntry 锁定非法远端元信息（负 size）按真错误处理：
// 保留条目并计 Failed——不可信的读数不得成为删除依据。
func TestVerify_NegativeRemoteSizeKeepsEntry(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	ref := evictRef("o/user/a")
	storeUnverified(t, env.pool, ref, 4)
	stat, _ := recordingStat(t, map[string]verifyRemote{ref.Path: {size: -1, mtime: verifyRemoteMTime}})

	stats, err := env.pool.VerifyOnce(context.Background(), 10, stat)
	if err != nil {
		t.Fatalf("VerifyOnce: %v", err)
	}
	if stats.Failed != 1 || stats.Removed != 0 || stats.Preserved != 0 {
		t.Fatalf("stats = %+v，期望 failed=1 且不删除", stats)
	}
	mustRecorded(t, env, ref)
	mustFileExist(t, env.pool, ref)
}

// TestVerify_ProtectedGroupSurvives 锁定成组保护：组内出现 awaiting_upload（尚未上传的数据）
// ⇒ 整组跳过，绝不因远端变化删掉尚待补传的本地数据。
func TestVerify_ProtectedGroupSurvives(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	whole := evictRef("o/user/a")
	part := evictRef("o/user/a")
	part.Part = &cache.Part{Window: 0, Off: 0, End: 4 << 20}
	storeAwaitingUpload(t, env.pool, whole, 4)
	storeUnverified(t, env.pool, part, 3)
	rec, ok := env.store.Get(part)
	if !ok {
		t.Fatal("前置：部分条目必须存在")
	}
	stat, calls := recordingStat(t, map[string]verifyRemote{rec.Path: {size: rec.Size + 1}})

	stats, err := env.pool.VerifyOnce(context.Background(), 10, stat)
	if err != nil {
		t.Fatalf("VerifyOnce: %v", err)
	}
	// 先证明核对确实选中了该组（否则「未删除」可能只是「没跑」）。
	if calls.Load() != 1 || stats.Checked != 1 {
		t.Fatalf("核对必须选中该组：calls=%d stats=%+v", calls.Load(), stats)
	}
	if stats.Removed != 0 {
		t.Fatalf("组内有 awaiting_upload ⇒ 不得删除任何条目，got %+v", stats)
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
		{"非末窗口：远端变大时窗口字节数仍相容（内容新鲜度靠 mtime 基线）", cache.Part{Window: 0, Off: 0, End: 512}, 512, 4096, true},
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
			// 陈旧同样需要两轮佐证：首轮只计数（保留），第二轮才清出。
			if stats.Removed != 0 {
				t.Fatalf("首轮不得因陈旧删条目（需两轮佐证），got %+v", stats)
			}
			again, aerr := env.pool.VerifyOnce(context.Background(), 10, stat)
			if aerr != nil {
				t.Fatalf("VerifyOnce(2): %v", aerr)
			}
			if again.Removed != 1 {
				t.Fatalf("第二轮 stats = %+v，期望清出", again)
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
	// 陈旧需两轮佐证：首轮只计数，第二轮才删（记账在第二轮回填）。
	for i := range 2 {
		if _, err := env.pool.VerifyOnce(context.Background(), 10, stat); err != nil {
			t.Fatalf("VerifyOnce(%d): %v", i, err)
		}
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
	testutil.WaitFor(t, testutil.ScaleTimeout(5*time.Second), func() bool {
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
	testutil.WaitFor(t, testutil.ScaleTimeout(5*time.Second), mustBecomeClean, "worker 首轮必须完成核对")
	cancel()
	env.pool.StopVerify()
}

// TestVerify_MultiVolumePoolPromotesPerVolume 锁定 C-1.6：多卷共池时核对按卷路由——Stat
// 回调收到的 ref 必须带正确 Volume，且两卷各自的 unverified 都能被升 clean（此前单卷视图
// 会让另一卷的条目永远停在 unverified，永不收敛）。
func TestVerify_MultiVolumePoolPromotesPerVolume(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes},
		cache.Config{Volumes: []string{"v", "w"}})
	refV := evictRef("o/user/a")
	refW := cache.EntryRef{Owner: "o", Volume: "w", Path: "o/user/b"}
	storeUnverified(t, env.pool, refV, 4)
	storeUnverified(t, env.pool, refW, 6)

	seenVolumes := make(map[string]int)
	var mu sync.Mutex
	stat := func(_ context.Context, ref cache.EntryRef) (int64, int64, error) {
		mu.Lock()
		seenVolumes[ref.Volume]++
		mu.Unlock()
		rec, ok := env.store.Get(ref)
		if !ok {
			return 0, 0, fs.ErrNotExist
		}
		return rec.Size, 0, nil
	}

	stats, err := env.pool.VerifyOnce(context.Background(), 10, stat)
	if err != nil {
		t.Fatalf("VerifyOnce: %v", err)
	}
	if stats.Promoted != 2 || stats.Removed != 0 {
		t.Fatalf("两卷的 unverified 都应升 clean：%+v", stats)
	}
	for _, ref := range []cache.EntryRef{refV, refW} {
		e, ok := env.store.Get(ref)
		if !ok || e.State != cache.StateClean {
			t.Fatalf("卷 %q 的条目应升 clean：%+v ok=%v", ref.Volume, e, ok)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if seenVolumes["v"] != 1 || seenVolumes["w"] != 1 {
		t.Fatalf("Stat 回调必须按卷路由：%v", seenVolumes)
	}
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
	// 陈旧需两轮佐证：解除 pin 后第一轮只计数，第二轮才清出。
	for i := range 2 {
		if _, err := env.pool.VerifyOnce(context.Background(), 10, stat); err != nil {
			t.Fatalf("VerifyOnce(%d): %v", i, err)
		}
	}
	mustNotRecorded(t, env, ref)
	mustFileGone(t, env.pool, ref)
}

// TestVerify_UnknownRootMemberProtectsGroup 锁定「未知盘成员 ⇒ 整组不动」：缺盘根时
// filepath.Join 会退化成相对路径，交给 Lstat/Remove 就可能误删进程工作目录下的同名文件；
// 因此与淘汰的 groupEvictableLocked 同口径——物理文件不可控的组一律跳过。
//
// 组由「完整条目在盘 0 + 同文件的部分条目在池外盘 9」构造（状态库按身份键存，同身份只能
// 有一条记录，故组内差异必须由 Part 体现）。
func TestVerify_UnknownRootMemberProtectsGroup(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	ref := evictRef("o/user/a")
	storeUnverified(t, env.pool, ref, 4)
	part := &cache.Part{Window: 0, Off: 0, End: 4 << 20}
	if err := env.store.Put(cache.Entry{Owner: "o", Volume: "v", Path: ref.Path, Part: part, Size: 2,
		State: cache.StateUnverified, Storage: 9}); err != nil {
		t.Fatalf("Put(unknown root): %v", err)
	}
	stat, calls := recordingStat(t, map[string]verifyRemote{ref.Path: {size: 5}}) // 陈旧

	stats, err := env.pool.VerifyOnce(context.Background(), 10, stat)
	if err != nil {
		t.Fatalf("VerifyOnce: %v", err)
	}
	if calls.Load() != 1 || stats.Checked != 1 {
		t.Fatalf("核对必须选中该组：calls=%d stats=%+v", calls.Load(), stats)
	}
	if stats.Removed != 0 {
		t.Fatalf("未知盘成员必须让整组跳过，got %+v", stats)
	}
	mustRecorded(t, env, ref)
	mustFileExist(t, env.pool, ref)
	partRef := evictRef("o/user/a")
	partRef.Part = part
	if _, ok := env.store.Get(partRef); !ok {
		t.Fatal("未知盘成员的记录也不得被删除")
	}
}

// TestVerify_GroupRecheckAfterSnapshot 锁定成组原子性：候选快照之后、判定之前并发写入的
// 待补传条目必须参与保护判定（锁内按 key 重取全组），不得被连带删除。
func TestVerify_GroupRecheckAfterSnapshot(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	ref := evictRef("o/user/a")
	storeUnverified(t, env.pool, ref, 4)
	part := &cache.Part{Window: 0, Off: 0, End: 4 << 20}
	// stat 在池锁外执行：此刻向同一文件写入一条 awaiting_upload 部分条目（模拟并发补传数据）。
	stat := func(context.Context, cache.EntryRef) (int64, int64, error) {
		if err := env.pool.Commit(cache.Entry{Owner: "o", Volume: "v", Path: ref.Path, Part: part,
			Size: 2, State: cache.StateAwaitingUpload, Storage: 0}); err != nil {
			return 0, 0, err
		}
		return 5, 0, nil // 远端大小不符 ⇒ 本来是「陈旧」
	}

	stats, err := env.pool.VerifyOnce(context.Background(), 10, stat)
	if err != nil {
		t.Fatalf("VerifyOnce: %v", err)
	}
	if stats.Checked != 1 {
		t.Fatalf("核对必须选中该组（否则跳过证明不成立）：%+v", stats)
	}
	if stats.Removed != 0 {
		t.Fatalf("组内新增的 awaiting_upload 必须使整组跳过，got %+v", stats)
	}
	mustRecorded(t, env, ref)
	mustFileExist(t, env.pool, ref)
	localOnly := evictRef("o/user/a")
	localOnly.Part = part
	if e, ok := env.store.Get(localOnly); !ok || e.State != cache.StateAwaitingUpload {
		t.Fatalf("待补传条目必须原样保留：%+v ok=%v", e, ok)
	}
}

// TestVerifyWorker_ConcurrentStartKeepsSingleLoop 锁定并发 StartVerify 只拉起一个循环：
// running 的判空与置位在同一临界区（p.mu）内完成。做法是让首轮的远端 Stat 阻塞，等全部
// StartVerify 返回后再放行——多个循环会各自发起一次 Stat，调用次数即可区分。
func TestVerifyWorker_ConcurrentStartKeepsSingleLoop(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	ref := evictRef("o/user/a")
	storeUnverified(t, env.pool, ref, 4)
	release := make(chan struct{})
	var calls atomic.Int64
	stat := func(context.Context, cache.EntryRef) (int64, int64, error) {
		calls.Add(1)
		<-release // 卡住首轮，让所有并发的 StartVerify 先返回
		return 4, verifyRemoteMTime, nil
	}

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { ; env.pool.StartVerify(context.Background(), time.Hour, 10, stat) })
	}
	wg.Wait()
	close(release)
	testutil.WaitFor(t, testutil.ScaleTimeout(5*time.Second), func() bool {
		e, ok := env.store.Get(ref)
		return ok && e.State == cache.StateClean
	}, "并发 Start 后仍必须有一轮核对把条目升 clean")
	env.pool.StopVerify()

	if got := calls.Load(); got != 1 {
		t.Fatalf("并发 Start 只能拉起一个循环，远端调用应为 1 次，got %d", got)
	}
}

// verifyRoundsAsNeeded 跑核对：远端**不存在**的判定需要两轮佐证（Entry.MissingRounds），
// 其它场景一轮即定论。返回**最后一轮**的统计。
// verifyRoundsAsNeeded 跑「否定结论需两轮佐证」的用例：首轮必须**不改动**（不删、不转、
// 不升），第二轮才给出最终结果。缺失与陈旧两类否定结论都走这条路径（2026-12-01：陈旧也
// 需要两轮佐证，见 applyVerifyResult）。
func verifyRoundsAsNeeded(t *testing.T, pool *cache.Pool, stat cache.StatFunc, replyErr error) cache.VerifyStats {
	t.Helper()
	ctx := context.Background()
	first, err := pool.VerifyOnce(ctx, 10, stat)
	if err != nil {
		t.Fatalf("VerifyOnce: %v", err)
	}
	if first.Removed != 0 || first.Preserved != 0 || first.Promoted != 0 {
		t.Fatalf("首轮不得改动条目（否定结论需两轮佐证），got %+v", first)
	}
	second, serr := pool.VerifyOnce(ctx, 10, stat)
	if serr != nil {
		t.Fatalf("VerifyOnce(2): %v", serr)
	}
	return second
}

// TestVerify_RemoteMissingRequiresTwoRounds 锁定「远端不存在需两轮佐证」：
// 外部后端（百度网盘）的元信息查询可能瞬时不可靠——对**存在**的对象报不存在（启动期索引
// 未就绪尤甚）。旧实现一轮即删，生产实测把刚写穿缓存的 4/5 个条目清空（缓存形同不存在）。
func TestVerify_RemoteMissingRequiresTwoRounds(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	ref := evictRef("o/user/two-rounds")
	storeUnverified(t, env.pool, ref, 5) // 自带物理文件
	stat, _ := recordingStat(t, nil)     // 未登记 ⇒ fs.ErrNotExist
	ctx := context.Background()

	first, err := env.pool.VerifyOnce(ctx, 10, stat)
	if err != nil {
		t.Fatalf("VerifyOnce(1): %v", err)
	}
	if first.Removed != 0 || first.Preserved != 0 {
		t.Fatalf("首轮不得删（需两轮佐证），got %+v", first)
	}
	if _, ok := env.store.Get(ref); !ok {
		t.Fatal("首轮后条目仍在（计数中）")
	}
	// 中途「远端又可见」⇒ 计数清零（不得累积成两轮后的误删）。
	visible, _ := recordingStat(t, map[string]verifyRemote{ref.Path: {size: 5, mtime: verifyRemoteMTime}})
	mid, merr := env.pool.VerifyOnce(ctx, 10, visible)
	if merr != nil {
		t.Fatalf("VerifyOnce(mid): %v", merr)
	}
	if mid.Removed != 0 {
		t.Fatalf("远端可见时不得删除，got %+v", mid)
	}
	// 再两轮缺失 ⇒ 删除
	for i := range 2 {
		if _, verr := env.pool.VerifyOnce(ctx, 10, stat); verr != nil {
			t.Fatalf("VerifyOnce(missing %d): %v", i, verr)
		}
	}
	if _, ok := env.store.Get(ref); ok {
		t.Fatal("连续两轮缺失后条目应被清出")
	}
}

// TestVerify_RemoteSizeMismatchRequiresTwoRounds 锁定「远端大小不一致需连续两轮佐证」。
//
// 为什么（与 MissingRounds 同根因）：外部网盘的元信息**大小**同样可能滞后/近似（新对象
// 可见性延迟、统计口径差异）。#1374 已为「判定不存在」加了双轮佐证，但「大小不一致 ⇒ 陈旧
// ⇒ 删」仍是**单轮**判定——一次瞬时错报大小就会把有效缓存删掉，用户下次读又要整份回源。
// 缓存是加速器：宁可多核一轮，也不要因一次不可靠读数损失命中。
//
// 判据（与缺失侧对称）：
//   - 首轮不一致 ⇒ 只计数、**保留**（stats.Removed == 0）；
//   - 次轮仍不一致 ⇒ 删；
//   - 中途任一轮**恢复一致** ⇒ 计数清零并升 clean（不得累积到下一轮误删）。
func TestVerify_RemoteSizeMismatchRequiresTwoRounds(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	ref := evictRef("o/user/stale-two-rounds")
	storeUnverified(t, env.pool, ref, 5)
	rec, ok := env.store.Get(ref)
	if !ok {
		t.Fatal("前置：条目必须存在")
	}
	wrong, _ := recordingStat(t, map[string]verifyRemote{rec.Path: {size: rec.Size + 1, mtime: verifyRemoteMTime}})
	ctx := context.Background()

	first, err := env.pool.VerifyOnce(ctx, 10, wrong)
	if err != nil {
		t.Fatalf("VerifyOnce(1): %v", err)
	}
	if first.Removed != 0 {
		t.Fatalf("首轮大小不一致不得删（需两轮佐证），got %+v", first)
	}
	if _, ok := env.store.Get(ref); !ok {
		t.Fatal("首轮后条目仍在（计数中）")
	}

	// 中途远端恢复一致 ⇒ 计数清零，条目升 clean。
	good, _ := recordingStat(t, map[string]verifyRemote{rec.Path: {size: rec.Size, mtime: verifyRemoteMTime}})
	mid, merr := env.pool.VerifyOnce(ctx, 10, good)
	if merr != nil {
		t.Fatalf("VerifyOnce(mid): %v", merr)
	}
	if mid.Removed != 0 || mid.Promoted != 1 {
		t.Fatalf("恢复一致应升 clean 且不删，got %+v", mid)
	}

	// 再两轮不一致 ⇒ 删。
	for i := range 2 {
		if _, verr := env.pool.VerifyOnce(ctx, 10, wrong); verr != nil {
			t.Fatalf("VerifyOnce(stale %d): %v", i, verr)
		}
	}
	if _, ok := env.store.Get(ref); ok {
		t.Fatal("连续两轮大小不一致后条目应被清出")
	}
	mustFileGone(t, env.pool, ref)
}

// TestVerify_ConcurrentWithPinIsRaceFree 锁定「核对路径读取 pin 状态时必须持池锁」。
//
// 背景（2026-12-01 自查）：`bumpEvidenceRounds` 早先名为 `...Locked` 却在**不持锁**的调用点
// 使用，内部经 `verifiableGroupLocked` 读了 `p.pins` / `p.closed` / `p.rebuilding`，而
// `Pin`/`Unpin` 正是持 `p.mu` 写这些字段——`p.pins` 是普通 map，读写并发可致崩溃。
// 本用例让核对与 Pin/Unpin 并发跑，用 `-race` 作为判据（去掉池锁即报 DATA RACE）。
//
// 因为判据是竞态检测器而非时间，用例本身是确定性的：一旦有未同步的 map 读写，`-race`
// 必然报告；没有则稳定通过。
func TestVerify_ConcurrentWithPinIsRaceFree(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	refs := make([]cache.EntryRef, 0, 16)
	for i := range 16 {
		ref := evictRef("o/user/race-" + string(rune('a'+i)))
		storeUnverified(t, env.pool, ref, 4)
		refs = append(refs, ref)
	}
	// 远端报「大小不符」⇒ 走 bumpEvidenceRounds（曾是不持锁读 pins 的那条路径）。
	stat, _ := recordingStat(t, map[string]verifyRemote{})

	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			for _, ref := range refs {
				env.pool.Pin(ref)
				env.pool.Unpin(ref)
			}
		}
	})
	for range 8 {
		if _, err := env.pool.VerifyOnce(context.Background(), 16, stat); err != nil {
			t.Fatalf("VerifyOnce: %v", err)
		}
	}
	close(stop)
	wg.Wait()
}
