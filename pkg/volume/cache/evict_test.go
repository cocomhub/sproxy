// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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

// newEvictEnv 构造淘汰测试环境；cfg 未显式给出的关键项补测试默认值
// （Watermark=1、MaxEntryBytes=1 MiB，与 newTestPool 对齐）。
func newEvictEnv(t *testing.T, st cache.Storage, cfg cache.Config) evictEnv {
	t.Helper()
	dir := t.TempDir()
	st.Root = filepath.Join(dir, "disk")
	statePath := filepath.Join(dir, "snapshot.json")
	store, err := cache.OpenStore(statePath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	cfg.Storages = []cache.Storage{st}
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

// storeClean / storeLocalOnly / storeUnverified 是各持久状态的落盘快捷方式。
func storeClean(t *testing.T, p *cache.Pool, ref cache.EntryRef, size int64) {
	t.Helper()
	storeState(t, p, ref, size, cache.StateClean)
}

func storeLocalOnly(t *testing.T, p *cache.Pool, ref cache.EntryRef, size int64) {
	t.Helper()
	storeState(t, p, ref, size, cache.StateLocalOnly)
}

func storeUnverified(t *testing.T, p *cache.Pool, ref cache.EntryRef, size int64) {
	t.Helper()
	storeState(t, p, ref, size, cache.StateUnverified)
}

// localPath 返回条目在盘 0 上的物理路径。
func localPath(p *cache.Pool, ref cache.EntryRef) string {
	return filepath.Join(p.Root(0), filepath.FromSlash(ref.LocalName()))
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

// TestEvict_NeverEvictsLocalOnly 锁定任务简报的核心语义：清空淘汰（target=0）只删 clean，
// local_only 的数据尚未上传远端，必须原样保留（记录 + 物理文件）。
func TestEvict_NeverEvictsLocalOnly(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	p := env.pool
	clean := evictRef("o/user/a")
	local := evictRef("o/user/b")
	storeClean(t, p, clean, 1)
	storeLocalOnly(t, p, local, 1)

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
	storeUnverified(t, p, unverified, 1)

	if _, err := p.EvictTo(0); err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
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
// （此处部分条目为 local_only）⇒ 整组跳过，clean 的完整条目也不得删除。
func TestEvict_GroupSkippedWhenMemberProtected(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	p := env.pool
	whole := evictRef("o/user/a")
	part := evictRef("o/user/a")
	part.Part = &cache.Part{Window: 0, Off: 0, End: 4 << 20}
	other := evictRef("o/user/b")

	storeClean(t, p, whole, 2)
	storeLocalOnly(t, p, part, 1)
	storeClean(t, p, other, 1)

	if _, err := p.EvictTo(0); err != nil {
		t.Fatalf("EvictTo: %v", err)
	}
	// 组 A 因 local_only 成员整组保留。
	mustExist(t, p, whole)
	mustFileExist(t, p, whole)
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

	testutil.WaitFor(t, 5*time.Second, func() bool {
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
	if len(res.Paths) != 1 {
		t.Fatalf("应尝试删除 1 个路径，got %v", res.Paths)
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

	if _, err := env.pool.EvictTo(0); err != nil {
		t.Fatalf("EvictTo: %v", err)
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

	w := p.NewEvictWorker(time.Hour) // 只靠 Start 的立即一轮，不依赖周期
	w.Start(context.Background())
	w.Stop() // Stop 等待 goroutine 退出 ⇒ 首轮必定已完成

	mustNotRecorded(t, env, evictRef("o/user/a")) // 更旧的一组先被淘汰，直到压回 512 KiB
	mustRecorded(t, env, evictRef("o/user/b"))    // 剩余 400 KiB <= 512 KiB
}

// TestEvictWorker_KeepsLocalOnly 锁定 worker 只淘汰 clean：超预算时 local_only 原样保留。
func TestEvictWorker_KeepsLocalOnly(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: 1 << 20}, cache.Config{Watermark: 0.5})
	p := env.pool
	e := cache.Entry{
		Owner: "o", Volume: "v", Path: "o/user/a", Size: 900 << 10,
		State: cache.StateLocalOnly, Storage: 0, AccessAt: 100,
	}
	if err := p.Commit(e); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	w := p.NewEvictWorker(time.Hour)
	w.Start(context.Background())
	w.Stop()

	mustRecorded(t, env, evictRef("o/user/a"))
}

// TestEvictWorker_StopWithoutStart 锁定未启动时 Stop 为空操作（不 panic、不阻塞）。
func TestEvictWorker_StopWithoutStart(t *testing.T) {
	t.Parallel()
	env := newEvictEnv(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes}, cache.Config{})
	w := env.pool.NewEvictWorker(0) // 0 ⇒ 默认周期
	w.Stop()
	w.Stop()
}
