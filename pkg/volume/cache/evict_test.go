// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// evictEnv 是淘汰测试的隔离环境：单盘池 + 状态库 + 快照路径（可重开验证持久化）。
type evictEnv struct {
	pool      *cache.Pool
	store     *cache.Store
	statePath string
}

// newEvictEnv 构造单盘淘汰测试环境。
func newEvictEnv(t *testing.T, st cache.Storage, cfg cache.Config) evictEnv {
	t.Helper()
	return newEvictEnvDisks(t, []cache.Storage{st}, cfg)
}

// newEvictEnvDisks 构造多盘淘汰测试环境；cfg 未显式给出的关键项补测试默认值
// （Watermark=1、MaxEntryBytes=1 MiB，与 newTestPool 对齐）。
func newEvictEnvDisks(t *testing.T, disks []cache.Storage, cfg cache.Config) evictEnv {
	t.Helper()
	dir := t.TempDir()
	for i := range disks {
		disks[i].Root = filepath.Join(dir, "disk"+strconv.Itoa(disks[i].Index))
	}
	statePath := filepath.Join(dir, "snapshot.json")
	store, err := cache.OpenStore(statePath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	cfg.Storages = disks
	cfg.Store = store
	if cfg.Watermark == 0 {
		cfg.Watermark = 1
	}
	if cfg.MaxEntryBytes == 0 {
		cfg.MaxEntryBytes = testEntryMaxBytes
	}
	p, err := cache.Open(cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if cerr := p.Close(); cerr != nil {
			t.Errorf("Close: %v", cerr)
		}
	})
	return evictEnv{pool: p, store: store, statePath: statePath}
}

// evictRef 构造单卷 v 的条目身份。
func evictRef(path string) cache.EntryRef {
	return cache.EntryRef{Owner: "o", Volume: "v", Path: path}
}

// storeState 经完整写入事务落一条指定状态的条目（物理文件真实存在）。
func storeState(t *testing.T, p *cache.Pool, ref cache.EntryRef, size int64, state cache.State) {
	t.Helper()
	h, err := p.BeginWrite(ref, size)
	if err != nil {
		t.Fatalf("BeginWrite(%s, %d): %v", ref.LocalName(), size, err)
	}
	t.Cleanup(h.Abort)
	if size > 0 {
		if _, werr := h.Write([]byte(strings.Repeat("x", int(size)))); werr != nil {
			t.Fatalf("Write(%s): %v", ref.LocalName(), werr)
		}
	}
	if cerr := h.Commit(size, state); cerr != nil {
		t.Fatalf("Commit(%s): %v", ref.LocalName(), cerr)
	}
}

// storeClean / storeAwaitingUpload / storeUnverified 是各持久状态的落盘快捷方式。
func storeClean(t *testing.T, p *cache.Pool, ref cache.EntryRef, size int64) {
	t.Helper()
	storeState(t, p, ref, size, cache.StateClean)
}

func storeAwaitingUpload(t *testing.T, p *cache.Pool, ref cache.EntryRef, size int64) {
	t.Helper()
	storeState(t, p, ref, size, cache.StateAwaitingUpload)
}

func storeUnverified(t *testing.T, p *cache.Pool, ref cache.EntryRef, size int64) {
	t.Helper()
	storeState(t, p, ref, size, cache.StateUnverified)
}

// diskPath 返回条目在指定盘上的物理路径。
func diskPath(p *cache.Pool, storage int, ref cache.EntryRef) string {
	return filepath.Join(p.Root(storage), filepath.FromSlash(ref.LocalName()))
}

// localPath 返回条目在盘 0 上的物理路径。
func localPath(p *cache.Pool, ref cache.EntryRef) string {
	return diskPath(p, 0, ref)
}

// mustExist / mustGone 断言条目记录仍在/已不在（Lookup 同时校验记录与物理文件）。
func mustExist(t *testing.T, p *cache.Pool, ref cache.EntryRef) {
	t.Helper()
	if _, ok := p.Lookup(ref); !ok {
		t.Fatalf("条目 %s 必须仍在", ref.LocalName())
	}
}

func mustGone(t *testing.T, p *cache.Pool, ref cache.EntryRef) {
	t.Helper()
	if _, ok := p.Lookup(ref); ok {
		t.Fatalf("条目 %s 应已被淘汰", ref.LocalName())
	}
}

// mustFileExist / mustFileGone 断言物理文件存在/不存在。
func mustFileExist(t *testing.T, p *cache.Pool, ref cache.EntryRef) {
	t.Helper()
	if info, err := os.Lstat(localPath(p, ref)); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("物理文件 %s 必须存在: %v", localPath(p, ref), err)
	}
}

func mustFileGone(t *testing.T, p *cache.Pool, ref cache.EntryRef) {
	t.Helper()
	if _, err := os.Lstat(localPath(p, ref)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("物理文件 %s 必须已删除: %v", localPath(p, ref), err)
	}
}

// mustRecorded / mustNotRecorded 只断言状态库记录（不探测物理文件，适用于
// 未经写入事务、直接 Commit 的合成条目）。
func mustRecorded(t *testing.T, env evictEnv, ref cache.EntryRef) {
	t.Helper()
	if _, ok := env.store.Get(ref); !ok {
		t.Fatalf("状态库必须仍有条目 %s", ref.LocalName())
	}
}

func mustNotRecorded(t *testing.T, env evictEnv, ref cache.EntryRef) {
	t.Helper()
	if _, ok := env.store.Get(ref); ok {
		t.Fatalf("状态库不应再有条目 %s", ref.LocalName())
	}
}

// TestEvict_NeverEvictsAwaitingUpload 锁定任务简报的核心语义：清空淘汰（target=0）只删 clean，
// awaiting_upload 的数据尚未上传远端，必须原样保留（记录 + 物理文件）。
func TestEvict_NeverEvictsAwaitingUpload(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	p := env.pool
	clean := evictRef("o/user/a")
	local := evictRef("o/user/b")
	storeClean(t, p, clean, 1)
	storeAwaitingUpload(t, p, local, 1)

	if _, err := p.EvictTo(0); err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	mustExist(t, p, local)
	mustFileExist(t, p, local)
	mustGone(t, p, clean)
	mustFileGone(t, p, clean)
}

// TestEvict_NeverEvictsUnverified 锁定 unverified（重建后未与远端核对）同样不可淘汰。
func TestEvict_NeverEvictsUnverified(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	p := env.pool
	unverified := evictRef("o/user/a")
	clean := evictRef("o/user/b")
	storeUnverified(t, p, unverified, 1)
	storeClean(t, p, clean, 1) // 对照：同一轮里 clean 必须真的被淘汰（否则「保留」可能只是没跑）

	if _, err := p.EvictTo(0); err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	mustGone(t, p, clean)
	mustExist(t, p, unverified)
	mustFileExist(t, p, unverified)
}

// TestEvict_GroupsPartsByPath 锁定成组淘汰：同一 (Owner,Volume,Path) 的完整条目与全部
// 部分条目一起淘汰；另一文件的组不受牵连。
//
// 用 accessAt 控制排序：组 A 更旧 ⇒ 先淘汰；target 只需释放 A 的 10 字节，故 B 必须保留。
func TestEvict_GroupsPartsByPath(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	p := env.pool
	whole := evictRef("o/user/a")
	partA := evictRef("o/user/a")
	partA.Part = &cache.Part{Window: 0, Off: 0, End: 4 << 20}
	partB := evictRef("o/user/a")
	partB.Part = &cache.Part{Window: 1, Off: 4 << 20, End: 8 << 20}
	other := evictRef("o/user/b")

	storeClean(t, p, whole, 4)
	storeClean(t, p, partA, 3)
	storeClean(t, p, partB, 3)
	storeClean(t, p, other, 100)

	// 组 A（完整 + 两个部分）设为最旧，组 B 设为最新。
	env.store.UpdateAccess(whole, 100)
	env.store.UpdateAccess(partA, 100)
	env.store.UpdateAccess(partB, 100)
	env.store.UpdateAccess(other, 200)

	used := int64(4 + 3 + 3 + 100)
	res, err := p.EvictTo(used - 10) // 只需释放组 A 的 10 字节（同组一起释放）
	if err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	if res.Groups != 1 || res.Entries != 3 || res.Bytes != 10 {
		t.Fatalf("result = %+v，期望 1 组 / 3 条目 / 10 字节", res)
	}
	mustGone(t, p, whole)
	mustGone(t, p, partA)
	mustGone(t, p, partB)
	mustFileGone(t, p, whole)
	mustFileGone(t, p, partA)
	mustFileGone(t, p, partB)
	mustExist(t, p, other)
	mustFileExist(t, p, other)
}

// TestEvict_GroupSkippedWhenMemberProtected 锁定成组原子性：组内任一条目不可淘汰
// （此处部分条目为 awaiting_upload）⇒ 整组跳过，clean 的完整条目也不得删除。
// TestEvict_GroupKeepsOnlyProtectedMembers 锁定淘汰单位是**条目**：组内 clean 成员照常淘汰，
// 受保护成员（`awaiting_upload` 唯一副本 / `unverified` 待核对）保留。
//
// 旧行为是「组内有受保护成员 ⇒ 整组跳过」，会让同文件的 clean 整文件条目被**连坐**、
// 永远淘汰不掉（缓存目的是加速常用内容，除唯一副本外都该让位）。用户口径（2026-12-03）：
// 「空间不足时所有已完成上传且核对一致的内容都应该支持淘汰，不应该有例外」。
func TestEvict_GroupKeepsOnlyProtectedMembers(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	p := env.pool
	whole := evictRef("o/user/a")
	part := evictRef("o/user/a")
	part.Part = &cache.Part{Window: 0, Off: 0, End: 4 << 20}
	other := evictRef("o/user/b")

	storeClean(t, p, whole, 2)
	storeAwaitingUpload(t, p, part, 1)
	storeClean(t, p, other, 1)

	if _, err := p.EvictTo(0); err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	// 组 A：clean 的整文件条目被淘汰，awaiting_upload 窗口条目保留（唯一副本）。
	mustGone(t, p, whole)
	mustFileGone(t, p, whole)
	mustExist(t, p, part)
	mustFileExist(t, p, part)
	// 组 B 全是 clean，照常淘汰。
	mustGone(t, p, other)
}

// TestEvict_PinnedSurvivesUntilUnpin 锁定 pin 保护与释放：pin 期间整组不可淘汰，
// Unpin 后恢复可淘汰。
func TestEvict_PinnedSurvivesUntilUnpin(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	p := env.pool
	ref := evictRef("o/user/a")
	storeClean(t, p, ref, 1)

	p.Pin(ref)
	if _, err := p.EvictTo(0); err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	mustExist(t, p, ref)
	mustFileExist(t, p, ref)

	p.Unpin(ref)
	if _, err := p.EvictTo(0); err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	mustGone(t, p, ref)
	mustFileGone(t, p, ref)
}

// TestEvict_PinRefCount 锁定引用计数：两次 Pin 后一次 Unpin 仍受保护，归零后才可淘汰。
func TestEvict_PinRefCount(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	p := env.pool
	ref := evictRef("o/user/a")
	storeClean(t, p, ref, 1)

	p.Pin(ref)
	p.Pin(ref)
	p.Unpin(ref)
	if _, err := p.EvictTo(0); err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	mustExist(t, p, ref)

	p.Unpin(ref)
	if _, err := p.EvictTo(0); err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	mustGone(t, p, ref)
}

// TestEvict_PartPinProtectsWholeGroup 锁定 pin 是文件级：pin 某一部分条目等价于保护整组。
func TestEvict_PartPinProtectsWholeGroup(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	p := env.pool
	whole := evictRef("o/user/a")
	part := evictRef("o/user/a")
	part.Part = &cache.Part{Window: 0, Off: 0, End: 4 << 20}
	storeClean(t, p, whole, 2)
	storeClean(t, p, part, 1)

	p.Pin(part)
	if _, err := p.EvictTo(0); err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	mustExist(t, p, whole)
	mustExist(t, p, part)

	p.Unpin(part)
	if _, err := p.EvictTo(0); err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	mustGone(t, p, whole)
	mustGone(t, p, part)
}

// TestEvict_PinLeaseExpires 锁定租约兜底：调用方忘记 Unpin 时，租约到期后条目重新可淘汰。
func TestEvict_PinLeaseExpires(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes},
		cache.Config{PinLease: 10 * time.Millisecond})
	p := env.pool
	ref := evictRef("o/user/a")
	storeClean(t, p, ref, 1)
	p.Pin(ref) // 故意不 Unpin

	testutil.WaitFor(t, testutil.ScaleTimeout(5*time.Second), func() bool {
		if _, err := p.EvictTo(0); err != nil {
			t.Fatalf("EvictTo: %v", err)
		}
		_, ok := p.Lookup(ref)
		return !ok
	}, "pin 租约过期后条目必须可被淘汰")
}

// newPolicy 构造只含用户优先级规则的缓存策略（默认动作 cache）。
func newPolicy(t *testing.T, rules ...cache.PolicyRule) *cache.Policy {
	t.Helper()
	pol, err := cache.NewPolicy(cache.PolicyConfig{
		DefaultAction: cache.ActionCache,
		Rules:         rules,
	}, cache.BuiltinContext{})
	if err != nil {
		t.Fatalf("NewPolicy: %v", err)
	}
	return pol
}

// TestEvict_PriorityBeforeLRU 锁定排序：低 priority 先淘汰，即使它最近被访问过（LRU 更晚）。
func TestEvict_PriorityBeforeLRU(t *testing.T) {
	t.Parallel()
	pol := newPolicy(t,
		cache.PolicyRule{Match: "cold", Action: cache.ActionCache, Priority: 1},
		cache.PolicyRule{Match: "hot", Action: cache.ActionCache, Priority: 9},
	)
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{Policy: pol})
	p := env.pool
	cold := evictRef("o/user/cold/a")
	hot := evictRef("o/user/hot/b")
	storeClean(t, p, cold, 1)
	storeClean(t, p, hot, 1)

	// cold 更新（accessAt 更大），纯 LRU 会先淘汰 hot；priority 应让 cold 先走。
	env.store.UpdateAccess(cold, 500)
	env.store.UpdateAccess(hot, 100)

	if _, err := p.EvictTo(1); err != nil { // 只需释放 1 字节
		t.Fatalf("EvictTo: %v", err)
	}
	mustGone(t, p, cold)
	mustExist(t, p, hot)
}

// TestEvict_OldestFirstWhenPriorityEqual 锁定同优先级按 accessAt 升序（先淘汰最旧）。
func TestEvict_OldestFirstWhenPriorityEqual(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	p := env.pool
	old := evictRef("o/user/x/a")
	fresh := evictRef("o/user/x/b")
	storeClean(t, p, old, 1)
	storeClean(t, p, fresh, 1)
	env.store.UpdateAccess(old, 100)
	env.store.UpdateAccess(fresh, 200)

	if _, err := p.EvictTo(1); err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	mustGone(t, p, old)
	mustExist(t, p, fresh)
}

// TestEvict_TieBreakByKey 锁定排序兜底键：priority 与 accessAt 都相同时按身份键字典序
// 决定顺序（结果确定性，不依赖 map 迭代顺序）。
func TestEvict_TieBreakByKey(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	p := env.pool
	first := evictRef("o/user/x/a")
	second := evictRef("o/user/x/b")
	storeClean(t, p, first, 1)
	storeClean(t, p, second, 1)
	env.store.UpdateAccess(first, 100)
	env.store.UpdateAccess(second, 100)

	if _, err := p.EvictTo(1); err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	mustGone(t, p, first) // 路径字典序在前的组先被淘汰
	mustExist(t, p, second)
}

// TestEvict_GroupOvershootsTarget 锁定「整组淘汰」可能超出目标：一旦选中一组就整组删除，
// 即使它的字节数已超过需要释放的量。
func TestEvict_GroupOvershootsTarget(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	p := env.pool
	big := evictRef("o/user/x/big")
	small := evictRef("o/user/x/small")
	storeClean(t, p, big, 5)
	storeClean(t, p, small, 1)
	env.store.UpdateAccess(big, 100)
	env.store.UpdateAccess(small, 200)

	res, err := p.EvictTo(6 - 1) // 只需释放 1 字节
	if err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	if res.Groups != 1 || res.Entries != 1 || res.Bytes != 5 {
		t.Fatalf("result = %+v，期望 1 组 / 1 条目 / 5 字节", res)
	}
	mustGone(t, p, big)
	mustExist(t, p, small)
}

// TestEvict_AtOrAboveUsageIsNoop 锁定 target >= 已用字节时不做任何淘汰。
func TestEvict_AtOrAboveUsageIsNoop(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	p := env.pool
	ref := evictRef("o/user/a")
	storeClean(t, p, ref, 3)

	res, err := p.EvictTo(3)
	if err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	if res.Groups != 0 || res.Entries != 0 || res.Bytes != 0 || len(res.Paths) != 0 {
		t.Fatalf("result = %+v，期望零结果", res)
	}
	mustExist(t, p, ref)
}

// TestEvict_PersistsSnapshot 锁定淘汰结果落盘：重新打开状态库后被淘汰条目不再出现。
func TestEvict_PersistsSnapshot(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	ref := evictRef("o/user/a")
	storeClean(t, env.pool, ref, 2)

	if _, err := env.pool.EvictTo(0); err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	reopened, err := cache.OpenStore(env.statePath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	if reopened.Len() != 0 {
		t.Fatalf("快照必须已落盘淘汰结果，仍有 %d 条", reopened.Len())
	}
}

// TestEvict_ReleasesAccounting 锁定淘汰的记账回填：摘除条目必须同步扣减该盘已用字节
// （`accounted` → `Selector.SetUsage`），否则选盘器会把该盘算得过满。用 Reserve 的容量
// 边界双向反证：淘汰前最多容纳 cap-已用，淘汰后必须多出被释放的字节。
func TestEvict_ReleasesAccounting(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	p := env.pool
	a := evictRef("o/user/a")
	b := evictRef("o/user/b")
	storeClean(t, p, a, 4)
	storeClean(t, p, b, 3)

	const used = int64(7)
	const capBytes = int64(testDiskMaxBytes)
	// 淘汰前：已用 7 ⇒ 最多还能腾出 cap-7（多 1 字节即无盘可容纳）。
	if err := p.Reserve(capBytes - used); err != nil {
		t.Fatalf("淘汰前 Reserve(cap-7) 应成功: %v", err)
	}
	if err := p.Reserve(capBytes - used + 1); !errors.Is(err, cache.ErrNoStorage) {
		t.Fatalf("淘汰前 Reserve(cap-6) 应失败，err=%v", err)
	}

	res, err := p.EvictTo(used - 4) // 只需释放组 a 的 4 字节
	if err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	if res.Bytes != 4 {
		t.Fatalf("res.Bytes = %d，期望 4", res.Bytes)
	}
	// 淘汰后：已用 3 ⇒ 最多还能腾出 cap-3；记账未扣减时这两个断言都会失败。
	if err := p.Reserve(capBytes - (used - 4)); err != nil {
		t.Fatalf("淘汰后 Reserve(cap-3) 应成功（记账必须已回填）: %v", err)
	}
	if err := p.Reserve(capBytes - (used - 4) + 1); !errors.Is(err, cache.ErrNoStorage) {
		t.Fatalf("淘汰后 Reserve(cap-2) 应失败，err=%v", err)
	}
}

// TestEvict_ClosedPool 锁定关闭后返回 ErrPoolClosed（不再改动状态库/物理文件）。
func TestEvict_ClosedPool(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	ref := evictRef("o/user/a")
	storeClean(t, env.pool, ref, 1)
	if err := env.pool.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := env.pool.EvictTo(0); !errors.Is(err, cache.ErrPoolClosed) {
		t.Fatalf("EvictTo err = %v, want ErrPoolClosed", err)
	}
	mustFileExist(t, env.pool, ref)
}

// TestEvict_EvictedFileRewrittenIsKept 锁定删除前复核的**大小**判据：旧记录（MTime=0）
// 没有 mtime 可比对，此时只能靠大小识别「同一物理名已被重新写入」，不得误删新文件。
func TestEvict_EvictedFileRewrittenIsKept(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	ref := evictRef("o/user/a")
	if err := env.pool.Commit(cache.Entry{
		Owner: "o", Volume: "v", Path: ref.Path, Size: 3,
		State: cache.StateClean, Storage: 0, AccessAt: 1, // MTime 故意为 0（旧快照形态）
	}); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	path := localPath(env.pool, ref)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if werr := os.WriteFile(path, []byte("rewritten-bytes"), 0o600); werr != nil {
		t.Fatalf("WriteFile: %v", werr)
	}

	res, err := env.pool.EvictTo(0)
	if err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	if res.Entries != 1 || len(res.Paths) != 1 {
		t.Fatalf("应摘除 1 条记录并尝试删除 1 个路径，got %+v", res)
	}
	if _, ok := env.store.Get(ref); ok {
		t.Fatal("淘汰必须先摘除记录（否则本用例无法区分「跳过删除」与「未执行淘汰」）")
	}
	if info, serr := os.Lstat(path); serr != nil || !info.Mode().IsRegular() {
		t.Fatalf("被重新写入的文件必须保留: %v", serr)
	}
}

// TestEvict_EvictedFileReplacedSameSizeIsKept 锁定删除前复核的 **mtime** 判据：同大小
// 但 mtime 变化说明文件已被替换，同样不得误删。
func TestEvict_EvictedFileReplacedSameSizeIsKept(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	ref := evictRef("o/user/a")
	storeClean(t, env.pool, ref, 4)
	recorded, ok := env.store.Get(ref)
	if !ok || recorded.MTime == 0 {
		t.Fatalf("前置：记录必须带 mtime，got %+v", recorded)
	}
	path := localPath(env.pool, ref)
	if werr := os.WriteFile(path, []byte("wxyz"), 0o600); werr != nil { // 同大小重写
		t.Fatalf("WriteFile: %v", werr)
	}
	replaced := time.Unix(0, recorded.MTime+int64(time.Second))
	if cerr := os.Chtimes(path, replaced, replaced); cerr != nil {
		t.Fatalf("Chtimes: %v", cerr)
	}

	res, err := env.pool.EvictTo(0)
	if err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	if res.Entries != 1 {
		t.Fatalf("应摘除 1 条记录，got %+v", res)
	}
	if _, ok := env.store.Get(ref); ok {
		t.Fatal("淘汰必须先摘除记录（否则本用例无法区分「跳过删除」与「未执行淘汰」）")
	}
	if info, serr := os.Lstat(path); serr != nil || !info.Mode().IsRegular() {
		t.Fatalf("被替换的文件必须保留: %v", serr)
	}
}

// TestEvictWorker_EvictsAboveWatermark 锁定后台 worker：固定盘已记账字节超过
// floor(MaxBytes*Watermark) 时，一轮巡检把该盘压回上限；Start/Stop 有显式生命周期。
func TestEvictWorker_EvictsAboveWatermark(t *testing.T) {
	t.Parallel()
	// 写路径不允许超过水位，故用 Commit 直接构造「历史遗留 / 水位调低」的超预算状态。
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: 1 << 20}, cache.Config{Watermark: 0.5})
	p := env.pool
	for i, path := range []string{"o/user/a", "o/user/b"} {
		e := cache.Entry{
			Owner: "o", Volume: "v", Path: path, Size: 400 << 10,
			State: cache.StateClean, Storage: 0, AccessAt: int64(100 + i),
		}
		if err := p.Commit(e); err != nil {
			t.Fatalf("Commit(%s): %v", path, err)
		}
	}

	// 直接跑一轮巡检（Start+Stop 立即取消的竞态与「首轮是否已开始」无关：本用例只验证
	// 单轮的淘汰口径；取消语义由 TestEvict_StopsOnCanceledContext 单独锁定）。
	p.NewEvictWorker(time.Hour).RunOnce(context.Background())

	mustNotRecorded(t, env, evictRef("o/user/a")) // 更旧的一组先被淘汰，直到压回 512 KiB
	mustRecorded(t, env, evictRef("o/user/b"))    // 剩余 400 KiB <= 512 KiB
}

// TestEvictWorker_KeepsAwaitingUpload 锁定 worker 只淘汰 clean：超预算时 awaiting_upload 原样保留。
func TestEvictWorker_KeepsAwaitingUpload(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: 1 << 20}, cache.Config{Watermark: 0.5})
	p := env.pool
	e := cache.Entry{
		Owner: "o", Volume: "v", Path: "o/user/a", Size: 900 << 10,
		State: cache.StateAwaitingUpload, Storage: 0, AccessAt: 100,
	}
	if err := p.Commit(e); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	clean := cache.Entry{
		Owner: "o", Volume: "v", Path: "o/user/b", Size: 900 << 10,
		State: cache.StateClean, Storage: 0, AccessAt: 100,
	}
	if err := p.Commit(clean); err != nil {
		t.Fatalf("Commit(clean): %v", err)
	}

	p.NewEvictWorker(time.Hour).RunOnce(context.Background())

	mustNotRecorded(t, env, evictRef("o/user/b")) // 对照：clean 必须真的被淘汰
	mustRecorded(t, env, evictRef("o/user/a"))
}

// TestPin_ClosedAndIdempotent 锁定 pin 的边界：未 Pin 直接 Unpin、重复 Unpin 均幂等
// （计数归零后条目必须可淘汰，不留幽灵引用）；池关闭后 Pin/Unpin 为空操作、不 panic。
func TestPin_ClosedAndIdempotent(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	p := env.pool
	ref := evictRef("o/user/a")
	storeClean(t, p, ref, 1)

	p.Unpin(ref) // 未 Pin 直接 Unpin：空操作
	p.Pin(ref)
	p.Unpin(ref)
	p.Unpin(ref) // 重复 Unpin：不得让计数/条目残留
	if _, err := p.EvictTo(0); err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	mustGone(t, p, ref)

	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	p.Pin(ref) // 关闭后为空操作
	p.Unpin(ref)
	p.Unpin(ref)
}

// TestEvictWorker_PerDiskOnlyTouchesOverBudgetDisk 锁定 worker 的单盘口径：只有超预算的
// 盘被淘汰到目标，其它盘（即使有存量）不受影响。
func TestEvictWorker_PerDiskOnlyTouchesOverBudgetDisk(t *testing.T) {
	t.Parallel()
	env := newEvictEnvDisks(t, []cache.Storage{
		{Index: 0, MaxBytes: 1 << 20},
		{Index: 1, MaxBytes: 1 << 20},
	}, cache.Config{Watermark: 0.5}) // 每盘目标 512 KiB
	p := env.pool
	// 盘 0 超预算（600K > 512K），且其条目比盘 1 的**更新**；盘 1 未超预算（300K）。
	// 若误用全池总量做目标，会先淘汰盘 1 更旧的条目 ⇒ 本用例的「盘 1 不动」断言失败。
	over := cache.Entry{
		Owner: "o", Volume: "v", Path: "o/user/a", Size: 600 << 10,
		State: cache.StateClean, Storage: 0, AccessAt: 300,
	}
	under := cache.Entry{
		Owner: "o", Volume: "v", Path: "o/user/b", Size: 300 << 10,
		State: cache.StateClean, Storage: 1, AccessAt: 100,
	}
	for _, e := range []cache.Entry{over, under} {
		if err := p.Commit(e); err != nil {
			t.Fatalf("Commit(%s): %v", e.Path, err)
		}
	}

	p.NewEvictWorker(time.Hour).RunOnce(context.Background())

	mustNotRecorded(t, env, evictRef("o/user/a")) // 盘 0 超预算 ⇒ 被压回目标
	mustRecorded(t, env, evictRef("o/user/b"))    // 盘 1 未超预算 ⇒ 不动
}

// TestEvictWorker_SkipsCrossDiskGroup 锁定单盘淘汰对「跨盘组」的处理：同一
// (Owner,Volume,Path) 的条目列表跨盘（正常路径由文件亲和阻止，这里直接改状态库构造
// 异常）⇒ 该组整组跳过，绝不在单盘淘汰里拆半。
func TestEvictWorker_SkipsCrossDiskGroup(t *testing.T) {
	t.Parallel()
	env := newEvictEnvDisks(t, []cache.Storage{
		{Index: 0, MaxBytes: 1 << 20},
		{Index: 1, MaxBytes: 1 << 20},
	}, cache.Config{Watermark: 0.5})
	p := env.pool
	part := &cache.Part{Window: 0, Off: 0, End: 4 << 20}
	entries := []cache.Entry{
		{Owner: "o", Volume: "v", Path: "o/user/x", Size: 400 << 10,
			State: cache.StateClean, Storage: 0, AccessAt: 100}, // 组的完整条目在盘 0
		{Owner: "o", Volume: "v", Path: "o/user/x", Part: part, Size: 1,
			State: cache.StateClean, Storage: 1, AccessAt: 200}, // 组的部分条目在盘 1（异常）
		{Owner: "o", Volume: "v", Path: "o/user/y", Size: 400 << 10,
			State: cache.StateClean, Storage: 0, AccessAt: 300}, // 盘 0 上的正常可淘汰组
	}
	for _, e := range entries {
		if err := p.Commit(e); err != nil {
			t.Fatalf("Commit(%s): %v", e.Path, err)
		}
	}

	p.NewEvictWorker(time.Hour).RunOnce(context.Background()) // 盘 0 已用 800 KiB > 512 KiB ⇒ 一轮淘汰

	whole := evictRef("o/user/x")
	partial := evictRef("o/user/x")
	partial.Part = part
	mustRecorded(t, env, whole)                   // 跨盘组整组跳过（盘 0 的完整条目也不得单独删）
	mustRecorded(t, env, partial)                 // 盘 1 的部分条目同样保留
	mustNotRecorded(t, env, evictRef("o/user/y")) // 只能淘汰盘 0 上的正常组
}

// TestEvict_CrossDiskGroupAnomalyAfterRebuild 锁定 C-1.4：配置变更后重启可能出现「整文件
// 条目在盘 0、Part 条目在盘 1」的跨盘异常组（文件亲和只能阻止正常路径，不能约束物理布局）。
//
// 判据：
//   - **单盘淘汰**（worker 按盘压水位）必须整组跳过——不得在单盘淘汰里拆半删除；
//   - **全池淘汰**（EvictTo）应把该组原子清出：记录与两个物理文件一起删除（成组原子性）。
//
// 构造走真实 Rebuild：盘上各放一个物理文件、状态库为空，重建按物理位置登记为 unverified；
// 再升 clean 后触发淘汰（比直接 Commit 更贴近「配置变更后重启」的实际形态）。
func TestEvict_CrossDiskGroupAnomalyAfterRebuild(t *testing.T) {
	t.Parallel()
	env := newEvictEnvDisks(t, []cache.Storage{
		{Index: 0, MaxBytes: 1 << 20},
		{Index: 1, MaxBytes: 1 << 20},
	}, cache.Config{Watermark: 0.5, Volumes: []string{"v"}})
	p := env.pool
	whole := evictRef("o/user/x")
	part := evictRef("o/user/x")
	part.Part = &cache.Part{Window: 0, Off: 0, End: testWindow}
	// 盘 0：完整条目 600 KiB（超过该盘 512 KiB 水位目标，足以触发单盘淘汰）。
	writePhysical(t, diskPath(p, 0, whole), bytes.Repeat([]byte{'w'}, 600<<10))
	// 盘 1：同 ref 的部分条目（异常跨盘布局）。
	writePhysical(t, diskPath(p, 1, part), []byte{'p'})

	if err := p.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	refs := []cache.EntryRef{whole, part}
	storages := make(map[string]int, len(refs))
	for _, ref := range refs {
		rec, ok := env.store.Get(ref)
		if !ok || rec.State != cache.StateUnverified {
			t.Fatalf("重建后 %s 应为 unverified：%+v ok=%v", ref.LocalName(), rec, ok)
		}
		storages[ref.LocalName()] = rec.Storage
		rec.State = cache.StateClean // 提升为可淘汰状态（大小不变，记账无需调整）
		if err := env.store.Put(rec); err != nil {
			t.Fatalf("Put(%s): %v", ref.LocalName(), err)
		}
	}

	p.NewEvictWorker(time.Hour).RunOnce(context.Background())
	for _, ref := range refs {
		mustRecorded(t, env, ref)
		if _, err := os.Lstat(diskPath(p, storages[ref.LocalName()], ref)); err != nil {
			t.Fatalf("单盘淘汰必须跳过跨盘组，%s 物理文件应保留: %v", ref.LocalName(), err)
		}
	}

	if _, err := p.EvictTo(0); err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	for _, ref := range refs {
		mustNotRecorded(t, env, ref)
		if _, err := os.Lstat(diskPath(p, storages[ref.LocalName()], ref)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("全池淘汰应成组删除 %s 的物理文件: %v", ref.LocalName(), err)
		}
	}
}

// writePhysical 在给定绝对路径写入一个物理条目文件（自动建中间目录）。
func writePhysical(t *testing.T, full string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatalf("MkdirAll(%s): %v", filepath.Dir(full), err)
	}
	if err := os.WriteFile(full, data, 0o600); err != nil {
		t.Fatalf("WriteFile(%s): %v", full, err)
	}
}

// TestEvictWorker_LeavesReserveSlack 锁定 worker 目标为「水位容量 - ReserveMin」：
// 若压到恰好水位容量，Pick 会因 Used+size+ReserveMin > 容量 而连 0 字节预检都失败
// （该盘停在不可缓存态）；留出 slack 后必须恢复这段余量。
func TestEvictWorker_LeavesReserveSlack(t *testing.T) {
	t.Parallel()
	const capBytes = int64(1 << 20)
	const reserve = int64(64 << 10)
	env := newEvictEnvDisks(t, []cache.Storage{{Index: 0, MaxBytes: capBytes}},
		cache.Config{Watermark: 1, ReserveMin: reserve})
	p := env.pool
	// 16 × 64 KiB = 恰好等于水位容量 1 MiB。
	for i := range 16 {
		e := cache.Entry{
			Owner: "o", Volume: "v", Path: fmt.Sprintf("o/user/x/f%02d", i),
			Size: reserve, State: cache.StateClean, Storage: 0, AccessAt: int64(100 + i),
		}
		if err := p.Commit(e); err != nil {
			t.Fatalf("Commit(%d): %v", i, err)
		}
	}
	// 淘汰前：已用 == 水位容量 ⇒ 余量为 0，连 0 字节预检也失败。
	if err := p.Reserve(0); !errors.Is(err, cache.ErrNoStorage) {
		t.Fatalf("淘汰前 Reserve(0) 应失败（无 ReserveMin 余量），err=%v", err)
	}

	p.NewEvictWorker(time.Hour).RunOnce(context.Background())

	// 目标 = 1 MiB - 64 KiB = 960 KiB ⇒ 恰好淘汰最旧的一组 64 KiB。
	if got := env.store.Len(); got != 15 {
		t.Fatalf("应恰好淘汰 1 组，剩余条目 = %d", got)
	}
	if err := p.Reserve(0); err != nil {
		t.Fatalf("淘汰后必须恢复 ReserveMin 余量（Reserve(0) 应成功）: %v", err)
	}
	if err := p.Reserve(1); !errors.Is(err, cache.ErrNoStorage) {
		t.Fatalf("已用恰为 水位容量-ReserveMin，Reserve(1) 应无余量，err=%v", err)
	}
}

// TestEvictWorker_StopWithoutStart 锁定未启动时 Stop 为空操作（不 panic、不阻塞）。
func TestEvictWorker_StopWithoutStart(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	w := env.pool.NewEvictWorker(0) // 0 ⇒ 默认周期
	w.Stop()
	w.Stop()
}

// TestEvict_CleanMembersEvictedDespiteProtectedSibling 锁定**用户口径**：空间不足时
// 「已完成上传且核对一致」（clean）的内容都必须可淘汰，**不因同文件还有其它状态的条目而被连坐**。
//
// 旧行为（`evictGroupEligible` 要求整组全 clean）：同文件的整文件条目是 clean、而其窗口条目是
// `awaiting_upload`/`unverified` 时，**整组**跳过 ⇒ clean 那份永远无法淘汰（唯一副本受保护是合理的，
// 但连坐 clean 就是纯占盘）。缓存的目的就是加速常用内容，唯一副本之外的都该让位。
func TestEvict_CleanMembersEvictedDespiteProtectedSibling(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	p := env.pool
	whole := evictRef("o/user/a")
	part := evictRef("o/user/a")
	part.Part = &cache.Part{Window: 0, Off: 0, End: 4 << 20}

	storeClean(t, p, whole, 2)         // 已完成上传 + 一致 ⇒ 应可淘汰
	storeAwaitingUpload(t, p, part, 1) // 唯一本地副本 ⇒ 必须保留

	if _, err := p.EvictTo(0); err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	mustGone(t, p, whole)
	mustFileGone(t, p, whole)
	mustExist(t, p, part)
	mustFileExist(t, p, part)
}

// TestEvict_UnverifiedSiblingDoesNotBlockClean 同上，但受保护成员是 `unverified`（待核对）。
func TestEvict_UnverifiedSiblingDoesNotBlockClean(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	p := env.pool
	whole := evictRef("o/user/b")
	part := evictRef("o/user/b")
	part.Part = &cache.Part{Window: 1, Off: 4 << 20, End: 8 << 20}

	storeClean(t, p, whole, 2)
	storeUnverified(t, p, part, 1)

	if _, err := p.EvictTo(0); err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	mustGone(t, p, whole)
	mustExist(t, p, part)
}

// TestEvictWorker_HeadroomDeadZone 锁定「水位死区」修复：used 未超过 limit、但已不足以放下
// 一条新条目（used > limit−headroom）时，worker 也必须淘汰——否则新窗口永远分配失败且
// 永不触发淘汰（真机：512MB 池 483MB=90%、重复读 0 命中）。
func TestEvictWorker_HeadroomDeadZone(t *testing.T) {
	t.Parallel()
	env := newEvictEnvDisks(t, []cache.Storage{
		{Index: 0, MaxBytes: 1 << 20},
	}, cache.Config{Watermark: 0.5, MaxEntryBytes: 64 << 10}) // limit=512K，headroom=64K ⇒ trigger=448K
	p := env.pool
	e := cache.Entry{
		Owner: "o", Volume: "v", Path: "o/user/deadzone", Size: 480 << 10,
		State: cache.StateClean, Storage: 0, AccessAt: 100,
	}
	if err := p.Commit(e); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	p.NewEvictWorker(time.Hour).RunOnce(context.Background())
	mustNotRecorded(t, env, evictRef("o/user/deadzone"))
}
