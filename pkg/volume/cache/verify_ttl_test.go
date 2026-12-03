// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

// verify_ttl_test.go 锁定 `policy[].ttl` 的核对维度语义（Decision.TTL 接线）：
//
//   - TTL 是**条目级核对到期时间**（`LastVerifyAt + effectiveTTL`），不是硬删除定时器；
//   - TTL 内跳过核对；到期进入候选（优先核对）；
//   - 核对一致 ⇒ 刷新 LastVerifyAt（条目保留）；TTL 本身不删条目；
//   - `awaiting_upload` 豁免（其数据尚未上传远端，核对无意义且删除会丢唯一副本）；
//   - 每轮**现算** TTL（规则/判定变更即时生效）；
//   - 未注入 TTLFunc（nil）⇒ 与历史行为一致：不做 TTL 过滤。

import (
	"context"
	"io/fs"
	"sync"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// ttlByPath 构造按远端路径路由 TTL 的 TTLFunc（未登记路径返回 0 = 按池周期）。
func ttlByPath(m map[string]time.Duration) cache.TTLFunc {
	return func(ref cache.EntryRef, _ int64) time.Duration { return m[ref.Path] }
}

// stampLastVerify 把条目的核对水位改写为 lastVerifyAt（Unix 秒）。
func stampLastVerify(t *testing.T, env evictEnv, ref cache.EntryRef, lastVerifyAt int64) {
	t.Helper()
	rec, ok := env.store.Get(ref)
	if !ok {
		t.Fatalf("前置：条目 %s 必须存在", ref.LocalName())
	}
	rec.LastVerifyAt = lastVerifyAt
	if err := env.store.Put(rec); err != nil {
		t.Fatalf("Put(%s): %v", ref.LocalName(), err)
	}
}

// orderRecordingStat 返回按调用顺序记录远端路径的 Stat，并按应答表回应（未登记 = 不存在）。
func orderRecordingStat(t *testing.T, replies map[string]verifyRemote) (cache.StatFunc, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var order []string
	stat := func(_ context.Context, ref cache.EntryRef) (int64, int64, error) {
		mu.Lock()
		order = append(order, ref.Path)
		mu.Unlock()
		r, ok := replies[ref.Path]
		if !ok {
			return 0, 0, fs.ErrNotExist
		}
		return r.size, r.mtime, r.err
	}
	return stat, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), order...)
	}
}

// TestVerify_TTLSkipsNotYetDue 锁定候选判定：TTL 内的条目跳过核对，已到期（含从未核对）
// 的条目进入候选。同时锁定「TTL 不是硬删除」——未到期条目原样保留。
func TestVerify_TTLSkipsNotYetDue(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	oldRef := evictRef("o/user/old")
	freshRef := evictRef("o/user/fresh")
	storeUnverified(t, env.pool, oldRef, 5)
	storeUnverified(t, env.pool, freshRef, 5)
	now := time.Now()
	stampLastVerify(t, env, oldRef, now.Add(-2*time.Hour).Unix())
	stampLastVerify(t, env, freshRef, now.Add(-time.Minute).Unix())

	stat, order := orderRecordingStat(t, map[string]verifyRemote{
		oldRef.Path: {size: 5}, freshRef.Path: {size: 5},
	})
	ttl := ttlByPath(map[string]time.Duration{
		oldRef.Path: 30 * time.Minute, freshRef.Path: 30 * time.Minute,
	})
	stats, err := env.pool.VerifyOnce(context.Background(), 10, stat, ttl)
	if err != nil {
		t.Fatalf("VerifyOnce: %v", err)
	}
	if got := order(); len(got) != 1 || got[0] != oldRef.Path {
		t.Fatalf("只有到期条目应被核对：got %v", got)
	}
	if stats.Checked != 1 {
		t.Fatalf("stats.Checked = %d，期望 1", stats.Checked)
	}
	// 未到期条目原样保留（TTL 本身不删除、不改状态）。
	if e, ok := env.store.Get(freshRef); !ok || e.State != cache.StateUnverified {
		t.Fatalf("未到期条目必须原样保留：%+v ok=%v", e, ok)
	}
	if e, ok := env.store.Get(oldRef); !ok || e.State != cache.StateClean {
		t.Fatalf("到期且一致的条目应升 clean：%+v ok=%v", e, ok)
	}
}

// TestVerify_TTLRefreshesAfterCheckAndNeverDeletes 锁定「TTL 到期 ≠ 删除」：到期条目核对
// 一致后刷新 LastVerifyAt 并保留；下一轮（仍在 TTL 内）不再核对。
func TestVerify_TTLRefreshesAfterCheckAndNeverDeletes(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	ref := evictRef("o/user/a")
	storeUnverified(t, env.pool, ref, 5)
	oldVerify := time.Now().Add(-2 * time.Hour).Unix()
	stampLastVerify(t, env, ref, oldVerify)

	stat, order := orderRecordingStat(t, map[string]verifyRemote{ref.Path: {size: 5}})
	ttl := ttlByPath(map[string]time.Duration{ref.Path: 30 * time.Minute})
	if _, err := env.pool.VerifyOnce(context.Background(), 10, stat, ttl); err != nil {
		t.Fatalf("首轮 VerifyOnce: %v", err)
	}
	e, ok := env.store.Get(ref)
	if !ok {
		t.Fatal("核对一致后条目必须保留（TTL 不删条目）")
	}
	if e.LastVerifyAt <= oldVerify || e.State != cache.StateClean {
		t.Fatalf("核对一致必须刷新 LastVerifyAt 并升 clean：%+v（旧=%d）", e, oldVerify)
	}
	// 第二轮：LastVerifyAt 已刷新且仍在 TTL 内 ⇒ 跳过（现算到期时间）。
	if _, err := env.pool.VerifyOnce(context.Background(), 10, stat, ttl); err != nil {
		t.Fatalf("次轮 VerifyOnce: %v", err)
	}
	if got := order(); len(got) != 1 {
		t.Fatalf("TTL 内不得重复核对：远端调用序列 %v", got)
	}
}

// TestVerify_TTLOrdersByDueTimeNotLastVerify 锁定到期时间排序：预算截断时按
// `LastVerifyAt + effectiveTTL` 升序先核最早到期者（而非最早 LastVerifyAt）。
func TestVerify_TTLOrdersByDueTimeNotLastVerify(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	// 两条都已到期，但到期先后与「最早核对」相反：B 的 LastVerifyAt 更早（now-2h）却因
	// TTL 更长而到期更晚（now-20m）；C 的 LastVerifyAt 更近（now-1h）但 TTL 短 ⇒ 最早到期
	// （now-30m）。budget=1 必须先核 C（旧按 LastVerifyAt 排序会错选 B）。
	refB := evictRef("o/user/b")
	refC := evictRef("o/user/c")
	refX := evictRef("o/user/x") // 未到期：LastVerifyAt 最近 + TTL 长
	for _, ref := range []cache.EntryRef{refB, refC, refX} {
		storeUnverified(t, env.pool, ref, 5)
	}
	now := time.Now()
	stampLastVerify(t, env, refB, now.Add(-2*time.Hour).Unix())
	stampLastVerify(t, env, refC, now.Add(-time.Hour).Unix())
	stampLastVerify(t, env, refX, now.Add(-time.Minute).Unix())
	ttl := ttlByPath(map[string]time.Duration{
		refB.Path: 100 * time.Minute, // due = now-20m
		refC.Path: 30 * time.Minute,  // due = now-30m（最早到期）
		refX.Path: 24 * time.Hour,    // due = now+~1d（未到期）
	})
	stat, order := orderRecordingStat(t, map[string]verifyRemote{
		refB.Path: {size: 5}, refC.Path: {size: 5}, refX.Path: {size: 5},
	})
	stats, err := env.pool.VerifyOnce(context.Background(), 1, stat, ttl)
	if err != nil {
		t.Fatalf("VerifyOnce: %v", err)
	}
	if stats.Checked != 1 {
		t.Fatalf("budget=1 应只核对一条：stats=%+v", stats)
	}
	if got := order(); len(got) != 1 || got[0] != refC.Path {
		t.Fatalf("应先核最早到期者 %q：got %v", refC.Path, got)
	}

	// 去掉预算后：B（due=now-20m）核对；X 未到期不参与。
	stat2, order2 := orderRecordingStat(t, map[string]verifyRemote{
		refB.Path: {size: 5}, refC.Path: {size: 5}, refX.Path: {size: 5},
	})
	if _, err := env.pool.VerifyOnce(context.Background(), 10, stat2, ttl); err != nil {
		t.Fatalf("VerifyOnce: %v", err)
	}
	if got := order2(); len(got) != 1 || got[0] != refB.Path {
		t.Fatalf("第二轮应只核 B（X 未到期、C 已核对且在 TTL 内）：got %v", got)
	}
}

// TestVerify_TTLComputedPerRound 锁定「每次现算」：同一进程内规则判定变更（TTL 变短）
// 立即影响下一轮候选，而非在 worker 启动时固化。
func TestVerify_TTLComputedPerRound(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	ref := evictRef("o/user/a")
	storeUnverified(t, env.pool, ref, 5)
	stampLastVerify(t, env, ref, time.Now().Add(-time.Minute).Unix())
	stat, order := orderRecordingStat(t, map[string]verifyRemote{ref.Path: {size: 5}})

	// 第一轮：TTL 1h ⇒ 未到期，跳过。
	if _, err := env.pool.VerifyOnce(context.Background(), 10, stat,
		ttlByPath(map[string]time.Duration{ref.Path: time.Hour})); err != nil {
		t.Fatalf("首轮 VerifyOnce: %v", err)
	}
	if got := order(); len(got) != 0 {
		t.Fatalf("TTL 内不得核对：%v", got)
	}
	// 第二轮：规则改写为 TTL 1ms ⇒ 立即到期，纳入核对（无需重启/重启 worker）。
	if _, err := env.pool.VerifyOnce(context.Background(), 10, stat,
		ttlByPath(map[string]time.Duration{ref.Path: time.Millisecond})); err != nil {
		t.Fatalf("次轮 VerifyOnce: %v", err)
	}
	if got := order(); len(got) != 1 || got[0] != ref.Path {
		t.Fatalf("TTL 变短后应立即纳入核对：%v", got)
	}
}

// TestVerify_TTLZeroMeansAlwaysDue 锁定「条目 TTL=0 ⇒ 无额外限制」：每轮都是候选
// （节流由 worker ticker 承担）。回归背景：曾把 0 回退为池 interval，而 LastVerifyAt 为
// 秒级、下一 tick 恰在精确边界 ⇒ 条目被整轮跳过、实际周期约 2× ttl_verify。
//
// 一致性锚点：nil TTLFunc（历史行为）与本用例的 zero TTLFunc 结果必须一致。
func TestVerify_TTLZeroMeansAlwaysDue(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	ref := evictRef("o/user/a")
	storeUnverified(t, env.pool, ref, 5)
	stat, order := orderRecordingStat(t, map[string]verifyRemote{ref.Path: {size: 5}})
	zeroTTL := ttlByPath(nil) // 恒 0 ⇒ 无额外限制

	// 刚核对（now/未来）也必须立即成为候选。
	stampLastVerify(t, env, ref, time.Now().Unix())
	if _, err := env.pool.VerifyOnce(context.Background(), 10, stat, zeroTTL); err != nil {
		t.Fatalf("VerifyOnce: %v", err)
	}
	if got := order(); len(got) != 1 {
		t.Fatalf("TTL=0 应每轮全部候选（刚核对过的条目也要核对）：%v", got)
	}

	// 与 nil TTLFunc（历史行为）一致：同样恒候选。
	stampLastVerify(t, env, ref, time.Now().Unix())
	if _, err := env.pool.VerifyOnce(context.Background(), 10, stat); err != nil {
		t.Fatalf("VerifyOnce(nil ttl): %v", err)
	}
	if got := order(); len(got) != 2 {
		t.Fatalf("nil TTLFunc 同样应恒候选（行为一致性）：%v", got)
	}
}

// TestVerify_TTLZeroConsecutiveRoundsAllDue 锁定确定性的「连续两轮」语义：第 1 轮核对后
// （LastVerifyAt=现在，秒级精度），第 2 轮必须仍到期——即使把时间调到「距到期还差 2 秒」
// （模拟 worker tick 与 `LastVerifyAt` 秒级截断叠出的边界抖动）。
//
// 回归背景（P2）：旧实现在 TTL=0 时把周期回退为池 interval，下一 tick 恰在
// `LastVerifyAt+interval` 附近 ⇒ 整轮跳过、实际周期约 2× interval。本用例在旧实现下
// **确定性**失败（due 在未来 2s ⇒ 跳过整轮）。
func TestVerify_TTLZeroConsecutiveRoundsAllDue(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	ref := evictRef("o/user/a")
	storeUnverified(t, env.pool, ref, 5)
	stat, order := orderRecordingStat(t, map[string]verifyRemote{ref.Path: {size: 5}})
	zeroTTL := ttlByPath(nil)

	// 第 1 轮：核对并刷新 LastVerifyAt。
	if _, err := env.pool.VerifyOnce(context.Background(), 10, stat, zeroTTL); err != nil {
		t.Fatalf("第 1 轮 VerifyOnce: %v", err)
	}
	first, ok := env.store.Get(ref)
	if !ok || first.LastVerifyAt == 0 {
		t.Fatalf("第 1 轮后必须记录 LastVerifyAt：%+v ok=%v", first, ok)
	}
	// 第 2 轮：把 LastVerifyAt 设为「池周期（约 24h）前的 now+2s」——若 TTL=0 被错误地
	// 回退为池周期，due 落在未来 2s ⇒ 整轮跳过；正确语义（TTL=0 = 无额外限制）仍恒到期。
	stampLastVerify(t, env, ref, time.Now().Add(-24*time.Hour+2*time.Second).Unix())
	if _, err := env.pool.VerifyOnce(context.Background(), 10, stat, zeroTTL); err != nil {
		t.Fatalf("第 2 轮 VerifyOnce: %v", err)
	}
	if got := order(); len(got) != 2 {
		t.Fatalf("两轮都必须到期（TTL=0 不得在 interval 边界附近跳过）：%v", got)
	}
}

// TestVerify_AwaitingUploadExemptFromTTL 锁定 awaiting_upload 豁免：极小 TTL + 多轮核对仍不核对、
// 不删除（其数据尚未上传远端，删除会丢补传依据）。
func TestVerify_AwaitingUploadExemptFromTTL(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	ref := evictRef("o/user/local")
	storeAwaitingUpload(t, env.pool, ref, 5)
	stampLastVerify(t, env, ref, time.Now().Add(-24*time.Hour).Unix())
	stat, order := orderRecordingStat(t, nil)
	ttl := ttlByPath(map[string]time.Duration{ref.Path: time.Millisecond})

	for round := range 3 {
		if _, err := env.pool.VerifyOnce(context.Background(), 10, stat, ttl); err != nil {
			t.Fatalf("第 %d 轮 VerifyOnce: %v", round+1, err)
		}
	}
	if got := order(); len(got) != 0 {
		t.Fatalf("awaiting_upload 不得参与核对：%v", got)
	}
	e, ok := env.store.Get(ref)
	if !ok || e.State != cache.StateAwaitingUpload {
		t.Fatalf("awaiting_upload 必须原样保留：%+v ok=%v", e, ok)
	}
	mustFileExist(t, env.pool, ref)
}

// TestVerify_NilTTLFuncKeepsLegacyBehavior 锁定 nil TTLFunc 的历史行为：不做 TTL 过滤
// （即使刚核对过也立即重新成为候选），现有调用方零回归。
func TestVerify_NilTTLFuncKeepsLegacyBehavior(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	ref := evictRef("o/user/a")
	storeUnverified(t, env.pool, ref, 5)
	stampLastVerify(t, env, ref, time.Now().Unix()) // 刚核对过
	stat, order := orderRecordingStat(t, map[string]verifyRemote{ref.Path: {size: 5}})

	if _, err := env.pool.VerifyOnce(context.Background(), 10, stat); err != nil {
		t.Fatalf("VerifyOnce: %v", err)
	}
	if got := order(); len(got) != 1 {
		t.Fatalf("nil TTLFunc 不得引入 TTL 过滤（历史行为）：%v", got)
	}
}

// TestVerifyWorker_AcceptsTTLFunc 锁定向后兼容的 variadic 接线：StartVerify 接受 TTLFunc
// 并用于候选判定（TTL 内的条目首轮不核对）。
func TestVerifyWorker_AcceptsTTLFunc(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	ref := evictRef("o/user/a")
	storeUnverified(t, env.pool, ref, 5)
	stampLastVerify(t, env, ref, time.Now().Unix()) // TTL 内
	stat, order := orderRecordingStat(t, map[string]verifyRemote{ref.Path: {size: 5}})

	env.pool.StartVerify(context.Background(), time.Hour, 10, stat,
		ttlByPath(map[string]time.Duration{ref.Path: time.Hour}))
	env.pool.StopVerify() // Stop 等待在途轮次结束

	if got := order(); len(got) != 0 {
		t.Fatalf("TTL 内 worker 不得核对：%v", got)
	}
	if e, ok := env.store.Get(ref); !ok || e.State != cache.StateUnverified {
		t.Fatalf("条目必须原样保留：%+v ok=%v", e, ok)
	}
}
