// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

// rebuild_layout_migration_test.go 覆盖**布局迁移的安全侧分支**（F1/F2 审查修复）：
//   - 清单缺失/损坏（layout 不可判定）时，盘缺席/迁移未完成/子目录不可读 ⇒ 绝不写 layout=1
//     （否则盘恢复后旧布局 awaiting_upload 唯一副本会被当孤儿删除）；
//   - layout 不可判定时无旧布局候选才认定 v1；有候选则保留盘上文件（preserveUnknown）；
//   - 已是 v1 但存留 LegacyPath 记录的跨重启搬正；
//   - LegacyPath 条目的物理删除（PurgePrefix 走 evictedFile.alts）；
//   - 旧清单缺 `layout` 字段的解码（缺省 = 0 且 known=true）。

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// openStoreOnCorruptManifest 写入损坏的清单并打开状态库（layout 不可判定：known=false）。
func openStoreOnCorruptManifest(t *testing.T, statePath string) *cache.Store {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(statePath), 0o700); err != nil {
		t.Fatalf("MkdirAll(state dir): %v", err)
	}
	if err := os.WriteFile(statePath, []byte("{broken-manifest"), 0o600); err != nil {
		t.Fatalf("WriteFile(corrupt manifest): %v", err)
	}
	store, err := cache.OpenStore(statePath)
	if err != nil {
		t.Fatalf("OpenStore(corrupt): %v", err)
	}
	return store
}

// openPoolAt 用给定盘/状态库打开池（盘根不可用时池降级、记录保留）。
func openPoolAt(t *testing.T, statePath string, store *cache.Store, disks map[int]string) *cache.Pool {
	t.Helper()
	storages := make([]cache.Storage, 0, len(disks))
	for idx := 0; idx < len(disks); idx++ {
		if root, ok := disks[idx]; ok {
			storages = append(storages, cache.Storage{Index: idx, Root: root, MaxBytes: testDiskMaxBytes})
		}
	}
	p, err := cache.Open(cache.Config{
		Storages:      storages,
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: testEntryMaxBytes,
		Volumes:       []string{"v"},
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return p
}

// TestRebuild_LayoutUnknownWithMissingDiskKeepsLayoutZero 锁定 F1：清单损坏（layout 不可判定）
// + 某数据盘本次未打开（该盘上是旧布局 awaiting_upload 唯一副本）⇒ 绝不能写 layout=1；
// 盘恢复后再次 Rebuild ⇒ 迁移成功、awaiting_upload 保留。
func TestRebuild_LayoutUnknownWithMissingDiskKeepsLayoutZero(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	disk0 := filepath.Join(base, "disk-0")
	blocked := filepath.Join(base, "disk-1")
	statePath := filepath.Join(base, "meta", "pool.json")
	// disk-1 用「根路径是普通文件」模拟未挂载/不可打开（跨平台可复现）。
	if err := os.WriteFile(blocked, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("WriteFile(blocker): %v", err)
	}
	store := openStoreOnCorruptManifest(t, statePath)
	if layout, known := store.Layout(); known || layout != 0 {
		t.Fatalf("损坏清单必须使布局不可判定，got layout=%d known=%v", layout, known)
	}
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	// 记录大小必须等于盘上文件（"keepme" 6 字节）：不符会被重建按物理事实降级为 unverified。
	if perr := store.Put(cache.Entry{Owner: "o", Volume: "v", Path: ref.Path, Size: 6,
		State: cache.StateAwaitingUpload, Storage: 1, LocalHash: "h"}); perr != nil {
		t.Fatalf("Put: %v", perr)
	}

	p := openPoolAt(t, statePath, store, map[int]string{0: disk0, 1: blocked})
	if err := p.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	if layout, known := store.Layout(); known || layout != 0 {
		t.Fatalf("盘未打开时不得写 layout=1，got layout=%d known=%v", layout, known)
	}
	if _, ok := store.Get(ref); !ok {
		t.Fatal("盘缺席的 awaiting_upload 记录必须保留")
	}
	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// 盘恢复：移除阻断文件、建目录并放旧布局 awaiting_upload 文件。
	if err := os.Remove(blocked); err != nil {
		t.Fatalf("Remove(blocker): %v", err)
	}
	writeDisk(t, base, "disk-1/o/user/a", "keepme")

	reopened, err := cache.OpenStore(statePath)
	if err != nil {
		t.Fatalf("OpenStore(reopen): %v", err)
	}
	if layout, known := reopened.Layout(); !known || layout != 0 {
		t.Fatalf("重启后应读到 layout=0 known=true，got layout=%d known=%v", layout, known)
	}
	p2 := openPoolAt(t, statePath, reopened, map[int]string{0: disk0, 1: blocked})
	t.Cleanup(func() { _ = p2.Close() })
	if err := p2.Rebuild(); err != nil {
		t.Fatalf("Rebuild(recovered): %v", err)
	}
	e, ok := reopened.Get(ref)
	if !ok || e.State != cache.StateAwaitingUpload || e.LegacyPath {
		t.Fatalf("盘恢复后 awaiting_upload 必须迁移且保持，got %+v ok=%v", e, ok)
	}
	if exists(t, filepath.Join(blocked, "o", "user", "a")) {
		t.Fatal("旧布局文件必须已迁移到新路径")
	}
	if !exists(t, filepath.Join(blocked, filepath.FromSlash(ref.LocalName()))) {
		t.Fatal("新布局文件必须存在")
	}
	if layout, known := reopened.Layout(); !known || layout != 1 {
		t.Fatalf("迁移完成后应 layout=1 known=true，got layout=%d known=%v", layout, known)
	}
}

// TestRebuild_LayoutUnknownNoLegacyCandidateAdoptsV1 锁定「无旧布局候选才认定 v1」：损坏清单
// + 盘上只有新布局文件 ⇒ 探测无候选 ⇒ layout=1，文件按首段归属登记 unverified。
func TestRebuild_LayoutUnknownNoLegacyCandidateAdoptsV1(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	disk0 := filepath.Join(base, "disk-0")
	statePath := filepath.Join(base, "meta", "pool.json")
	store := openStoreOnCorruptManifest(t, statePath)
	writeDisk(t, disk0, "v/o/user/a", "data")

	p := openPoolAt(t, statePath, store, map[int]string{0: disk0})
	t.Cleanup(func() { _ = p.Close() })
	if err := p.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	if layout, known := store.Layout(); !known || layout != 1 {
		t.Fatalf("无旧布局候选应认定 layout=1，got layout=%d known=%v", layout, known)
	}
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	if e, ok := store.Get(ref); !ok || e.State != cache.StateUnverified {
		t.Fatalf("新布局文件必须登记 unverified，got %+v ok=%v", e, ok)
	}
}

// TestRebuild_LayoutUnknownPreservesUnknownFiles 锁定 preserveUnknown：损坏清单 + 无法归属的
// 旧布局候选 ⇒ layout 保持 0 且**不删除**盘上文件（盘恢复/状态修复后可再迁移）。
func TestRebuild_LayoutUnknownPreservesUnknownFiles(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	disk0 := filepath.Join(base, "disk-0")
	statePath := filepath.Join(base, "meta", "pool.json")
	store := openStoreOnCorruptManifest(t, statePath)
	writeDisk(t, disk0, "zzz/user/ambiguous", "data")

	p := openPoolAt(t, statePath, store, map[int]string{0: disk0})
	t.Cleanup(func() { _ = p.Close() })
	if err := p.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	if layout, known := store.Layout(); known || layout != 0 {
		t.Fatalf("存在旧布局候选时必须保持布局不可判定，got layout=%d known=%v", layout, known)
	}
	if !exists(t, filepath.Join(disk0, "zzz", "user", "ambiguous")) {
		t.Fatal("布局不可判定时不得删除无法归属的文件")
	}
	if n := store.Len(); n != 0 {
		t.Fatalf("store len=%d, want 0（不可判定的文件不登记）", n)
	}
}

// TestRebuild_RelocatesLegacyPathRecordAcrossRestart 锁定 relocateLegacyRecords：已是 v1 的池
// 上存留的 LegacyPath 记录，重启 Rebuild 时把旧文件搬正并清除标记。
func TestRebuild_RelocatesLegacyPathRecordAcrossRestart(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	disk0 := filepath.Join(base, "disk-0")
	statePath := filepath.Join(base, "meta", "pool.json")
	store, err := cache.OpenStore(statePath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	store.SetLayout(1)
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	if perr := store.Put(cache.Entry{Owner: "o", Volume: "v", Path: ref.Path, Size: 6,
		State: cache.StateAwaitingUpload, Storage: 0, LocalHash: "h", LegacyPath: true}); perr != nil {
		t.Fatalf("Put: %v", perr)
	}
	if ferr := store.Flush(); ferr != nil {
		t.Fatalf("Flush: %v", ferr)
	}
	writeDisk(t, disk0, "o/user/a", "keepme")

	p := openPoolAt(t, statePath, store, map[int]string{0: disk0})
	t.Cleanup(func() { _ = p.Close() })
	if err := p.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	e, ok := store.Get(ref)
	if !ok || e.LegacyPath || e.State != cache.StateAwaitingUpload {
		t.Fatalf("LegacyPath 记录必须搬正且保持 awaiting_upload，got %+v ok=%v", e, ok)
	}
	if exists(t, filepath.Join(disk0, "o", "user", "a")) {
		t.Fatal("旧布局文件必须已搬正")
	}
	if !exists(t, filepath.Join(disk0, filepath.FromSlash(ref.LocalName()))) {
		t.Fatal("新布局文件必须存在")
	}
}

// TestPurge_RemovesLegacyPathPhysicalFile 锁定 LegacyPath 条目的物理删除：PurgePrefix 走
// evictedFile.alts，新路径不存在时按旧布局名删除。
func TestPurge_RemovesLegacyPathPhysicalFile(t *testing.T) {
	t.Parallel()
	pool := openTestPool(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes})
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	storeEntry := cache.Entry{Owner: "o", Volume: "v", Path: ref.Path, Size: 4,
		State: cache.StateAwaitingUpload, Storage: 0, LocalHash: "h", LegacyPath: true}
	if err := pool.Commit(storeEntry); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	legacy := filepath.Join(pool.Root(0), "o", "user", "a")
	writeDisk(t, pool.Root(0), "o/user/a", "data")

	removed, _, _, err := pool.PurgePrefix("v", "", true)
	if err != nil {
		t.Fatalf("PurgePrefix: %v", err)
	}
	if removed != 1 {
		t.Fatalf("removed=%d, want 1", removed)
	}
	if exists(t, legacy) {
		t.Fatal("LegacyPath 条目的旧布局物理文件必须被删除（alts 兜底）")
	}
	if _, ok := pool.Entry(ref); ok {
		t.Fatal("记录必须已摘除")
	}
	if _, ok := pool.Lookup(ref); ok {
		t.Fatal("条目不得再命中")
	}
}

// TestStore_ManifestWithoutLayoutFieldDecodesLegacyLayout 锁定旧清单（缺 `layout` 字段）的
// 解码：layout=0 且 known=true（交给启动重建判定是否需要迁移，而不是当损坏处理）。
func TestStore_ManifestWithoutLayoutFieldDecodesLegacyLayout(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	statePath := filepath.Join(base, "meta", "pool.json")
	if err := os.MkdirAll(filepath.Dir(statePath), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	// 合法 schema v3 清单，但**没有** layout 字段（旧版本写出的形态）。
	const manifest = `{"version":3,"gen":7,"locals_complete":true,"shards":[]}`
	if err := os.WriteFile(statePath, []byte(manifest), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	store, err := cache.OpenStore(statePath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	layout, known := store.Layout()
	if !known || layout != 0 {
		t.Fatalf("缺 layout 字段应解为布局 0 已知，got layout=%d known=%v", layout, known)
	}
}

// TestRebuild_LayoutUnknownMissingDiskWithoutRecords 锁定 allDisksOpen 守卫的**专属场景**：
// 清单损坏（布局不可判定）+ 某配置盘未打开 + 该盘上**没有任何状态库记录**（只有物理文件）。
//
// 为什么必须单独覆盖：既有 TestRebuild_LayoutUnknownWithMissingDiskKeepsLayoutZero 预先给了
// 缺席盘一条记录 ⇒ `migrateRecords` 已因 `p.roots[1]` 缺失返回 complete=false，只覆盖
// migrateComplete 路径；删掉 allDisksOpen 守卫后该用例仍绿。本用例中 migrateRecords 与
// probe（只遍历已打开盘）都「完成」，唯一阻断写 layout=1 的就是 allDisksOpen。
func TestRebuild_LayoutUnknownMissingDiskWithoutRecords(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	disk0 := filepath.Join(base, "disk-0")
	disk1 := filepath.Join(base, "disk-1")
	hidden := filepath.Join(base, "disk-1-hidden")
	statePath := filepath.Join(base, "meta", "pool.json")
	// 先把旧布局物理文件放在 disk-1 上（唯一副本），再把 disk-1 换成普通文件模拟未挂载
	// （Windows 无法对目录 chmod 000，用「根路径是文件」跨平台模拟 OpenRoot 失败）。
	writeDisk(t, base, "disk-1/o/user/a", "keepme")
	if err := os.Rename(disk1, hidden); err != nil {
		t.Fatalf("Rename(disk1): %v", err)
	}
	if err := os.WriteFile(disk1, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("WriteFile(blocker): %v", err)
	}
	store := openStoreOnCorruptManifest(t, statePath)
	// 关键：**不**给 disk-1 放任何状态库记录（只有物理文件）。

	p := openPoolAt(t, statePath, store, map[int]string{0: disk0, 1: disk1})
	if err := p.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	if layout, known := store.Layout(); known || layout != 0 {
		t.Fatalf("配置盘未打开时不得写 layout=1（allDisksOpen 守卫），got layout=%d known=%v", layout, known)
	}
	if n := store.Len(); n != 0 {
		t.Fatalf("store len=%d, want 0", n)
	}
	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// 盘恢复后（清单仍损坏 ⇒ 布局仍不可判定）：再次 Rebuild 仍不得删除该盘上的旧布局文件
	// （migrateRecords 不会碰它、probe 会看到候选 ⇒ 保持 0；常规扫描 preserveUnknown 不删）。
	if rerr := os.Remove(disk1); rerr != nil {
		t.Fatalf("Remove(blocker): %v", rerr)
	}
	if rerr := os.Rename(hidden, disk1); rerr != nil {
		t.Fatalf("Rename(restore): %v", rerr)
	}
	reopened, err := cache.OpenStore(statePath)
	if err != nil {
		t.Fatalf("OpenStore(reopen): %v", err)
	}
	if layout, _ := reopened.Layout(); layout != 0 {
		t.Fatalf("清单仍损坏时 layout 必须保持 0，got %d", layout)
	}
	p2 := openPoolAt(t, statePath, reopened, map[int]string{0: disk0, 1: disk1})
	t.Cleanup(func() { _ = p2.Close() })
	if err := p2.Rebuild(); err != nil {
		t.Fatalf("Rebuild(recovered): %v", err)
	}
	if !exists(t, filepath.Join(disk1, "o", "user", "a")) {
		t.Fatal("布局不可判定时恢复的盘上旧布局文件不得被删除")
	}
}

// TestRebuild_LayoutKnownMissingDiskWithoutRecords 锁定 layoutKnown=true 分支的 allDisksOpen
// 守卫：清单健康（layout=0）+ 某配置盘未打开 + 该盘上无记录 ⇒ 迁移不得判定完成。
//
// 该分支里缺失盘不在 indexes，migrateRecords 与 migrateDiskOrphans 都不会失败 ⇒ 唯一阻断
// 写 layout=1 的就是 allDisksOpen（删掉守卫该用例必红）。
func TestRebuild_LayoutKnownMissingDiskWithoutRecords(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	disk0 := filepath.Join(base, "disk-0")
	disk1 := filepath.Join(base, "disk-1")
	hidden := filepath.Join(base, "disk-1-hidden")
	statePath := filepath.Join(base, "meta", "pool.json")
	writeDisk(t, base, "disk-1/o/user/a", "keepme")
	if err := os.Rename(disk1, hidden); err != nil {
		t.Fatalf("Rename(disk1): %v", err)
	}
	if err := os.WriteFile(disk1, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("WriteFile(blocker): %v", err)
	}
	store, err := cache.OpenStore(statePath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	store.SetLayout(0) // 清单健康且明确声明旧布局

	p := openPoolAt(t, statePath, store, map[int]string{0: disk0, 1: disk1})
	if rerr := p.Rebuild(); rerr != nil {
		t.Fatalf("Rebuild: %v", rerr)
	}
	if layout, known := store.Layout(); !known || layout != 0 {
		t.Fatalf("配置盘未打开时 layoutKnown 分支也不得写 layout=1，got layout=%d known=%v", layout, known)
	}
	if cerr := p.Close(); cerr != nil {
		t.Fatalf("Close: %v", cerr)
	}

	// 盘恢复 ⇒ 再次 Rebuild 迁移成功（layoutKnown 清单保持健康）。
	if rerr := os.Remove(disk1); rerr != nil {
		t.Fatalf("Remove(blocker): %v", rerr)
	}
	if rerr := os.Rename(hidden, disk1); rerr != nil {
		t.Fatalf("Rename(restore): %v", rerr)
	}
	reopened, err := cache.OpenStore(statePath)
	if err != nil {
		t.Fatalf("OpenStore(reopen): %v", err)
	}
	p2 := openPoolAt(t, statePath, reopened, map[int]string{0: disk0, 1: disk1})
	t.Cleanup(func() { _ = p2.Close() })
	if err := p2.Rebuild(); err != nil {
		t.Fatalf("Rebuild(recovered): %v", err)
	}
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	if e, ok := reopened.Get(ref); !ok || e.State != cache.StateUnverified {
		t.Fatalf("盘恢复后旧布局孤儿应登记 unverified，got %+v ok=%v", e, ok)
	}
	if !exists(t, filepath.Join(disk1, filepath.FromSlash(ref.LocalName()))) {
		t.Fatal("新布局文件必须存在")
	}
	if layout, known := reopened.Layout(); !known || layout != 1 {
		t.Fatalf("迁移完成后应 layout=1 known=true，got layout=%d known=%v", layout, known)
	}
}
