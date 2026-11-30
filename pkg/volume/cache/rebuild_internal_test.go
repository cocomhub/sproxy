// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// newInternalRebuildPool 构造一个 package cache 内可见的测试池（与外部测试同口径）。
func newInternalRebuildPool(t *testing.T, volumes ...string) (*Pool, *Store, string, string) {
	t.Helper()
	base := t.TempDir()
	root := filepath.Join(base, "disk")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatalf("MkdirAll(disk): %v", err)
	}
	statePath := filepath.Join(base, "meta", "pool.json")
	store, err := OpenStore(statePath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	p, err := Open(Config{
		Storages:      []Storage{{Index: 0, Root: root, MaxBytes: 1 << 20}},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: 1 << 20,
		Volumes:       volumes,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if cerr := p.Close(); cerr != nil {
			t.Errorf("Close: %v", cerr)
		}
	})
	return p, store, statePath, root
}

// TestRebuild_CleansOnlyOwnStateTemps 锁定状态库临时文件清理的**作用域**：只删本池前缀的
// 残留，同目录下另一个池（或其它元数据）的临时文件一律不动。
func TestRebuild_CleansOnlyOwnStateTemps(t *testing.T) {
	t.Parallel()
	p, _, statePath, _ := newInternalRebuildPool(t, "v")
	stateDir := filepath.Dir(statePath)
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("MkdirAll(state dir): %v", err)
	}
	own := stateTempPrefix(statePath)
	if !strings.HasPrefix(own, stateTempBase) || !strings.Contains(own, "pool") {
		t.Fatalf("own prefix must embed the pool tag, got %q", own)
	}
	mine := []string{own + "1234567890" + stateTempSuffix, own + "abcdef" + stateTempSuffix}
	for _, name := range mine {
		if err := os.WriteFile(filepath.Join(stateDir, name), []byte("{}"), 0o600); err != nil {
			t.Fatalf("WriteFile(%q): %v", name, err)
		}
	}
	// 另一个池的同形临时文件（同目录、同 base 前缀、不同池标识）必须保留。
	other := `.cache-state-otherpool-abcdef` + stateTempSuffix
	keep := []string{other, "other.tmp", ".cache-state-123456789.json", "notes.txt"}
	for _, name := range keep {
		if err := os.WriteFile(filepath.Join(stateDir, name), []byte("x"), 0o600); err != nil {
			t.Fatalf("WriteFile(%q): %v", name, err)
		}
	}

	if err := p.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	for _, name := range mine {
		if _, err := os.Lstat(filepath.Join(stateDir, name)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("own state temp %q must be removed, err=%v", name, err)
		}
	}
	for _, name := range keep {
		if _, err := os.Lstat(filepath.Join(stateDir, name)); err != nil {
			t.Fatalf("%q must be kept (only this pool's temps are cache-owned): %v", name, err)
		}
	}
}

// TestRebuild_RejectsWritesWhileRebuilding 锁定重建期间的写入门禁：BeginWrite / Commit /
// InvalidatePrefix 一律返回 ErrRebuilding（让上层 fail-open 直连远端），重建结束后恢复。
func TestRebuild_RejectsWritesWhileRebuilding(t *testing.T) {
	t.Parallel()
	p, _, _, _ := newInternalRebuildPool(t, "v")

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	p.rebuildHook = func() {
		once.Do(func() { close(entered) })
		<-release
	}
	done := make(chan error, 1)
	go func() { done <- p.Rebuild() }()
	<-entered

	ref := EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	if _, err := p.BeginWrite(ref, 4); !errors.Is(err, ErrRebuilding) {
		t.Errorf("BeginWrite during rebuild = %v, want ErrRebuilding", err)
	}
	if err := p.Commit(Entry{Owner: "o", Volume: "v", Path: ref.Path, Size: 4, State: StateUnverified, Storage: 0}); !errors.Is(err, ErrRebuilding) {
		t.Errorf("Commit during rebuild = %v, want ErrRebuilding", err)
	}
	if err := p.InvalidatePrefix("v", "o/user"); !errors.Is(err, ErrRebuilding) {
		t.Errorf("InvalidatePrefix during rebuild = %v, want ErrRebuilding", err)
	}

	close(release)
	if err := <-done; err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	// 重建结束后写入恢复（不再返回 ErrRebuilding）。
	h, err := p.BeginWrite(ref, 4)
	if err != nil {
		t.Fatalf("BeginWrite after rebuild: %v", err)
	}
	t.Cleanup(h.Abort)
}

// TestRebuild_KeepsStateWhenRecordMTimeZero 覆盖 recordMatchesDisk 的 mtime 缺省分支：
// 记录 MTime==0（旧快照/外部写入）而盘索引与大小一致 ⇒ 视为一致、保留原状态（不降级）。
func TestRebuild_KeepsStateWhenRecordMTimeZero(t *testing.T) {
	t.Parallel()
	p, store, _, root := newInternalRebuildPool(t, "v")
	full := filepath.Join(root, "v", "o", "user", "a")
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(full, []byte("data"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	ref := EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	if err := store.Put(Entry{
		Owner: ref.Owner, Volume: ref.Volume, Path: ref.Path,
		Size: 4, MTime: 0, State: StateClean, Storage: 0, AccessAt: 99,
	}); err != nil {
		t.Fatalf("Put: %v", err)
	}

	if err := p.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	e, ok := store.Get(ref)
	if !ok {
		t.Fatal("record must survive")
	}
	if e.State != StateClean || e.AccessAt != 99 || e.MTime != 0 || e.Rebuilt {
		t.Fatalf("MTime==0 record with matching size/disk must be retained untouched, got %+v", e)
	}
}

// TestRebuild_SkipsUndeclaredVolumeAttribution 锁定归属只认已声明卷：多卷共池时，状态库中
// 指向**未声明**卷（池配置变更后的遗留）的同路径/同 owner 记录不得把物理文件归属过去。
func TestRebuild_SkipsUndeclaredVolumeAttribution(t *testing.T) {
	t.Parallel()
	p, store, _, root := newInternalRebuildPool(t, "v1", "v2")
	// 遗留记录：卷 v3 已不在本池声明集合中，但同 owner/同路径都能“推断”到它。
	for _, e := range []Entry{
		{Owner: "o", Volume: "v3", Path: "o/user/a", Size: 1, State: StateClean, Storage: 0},
		{Owner: "o", Volume: "v3", Path: "o/user/other", Size: 1, State: StateClean, Storage: 0},
	} {
		if err := store.Put(e); err != nil {
			t.Fatalf("Put(%q): %v", e.Path, err)
		}
	}
	full := filepath.Join(root, "v", "o", "user", "a")
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(full, []byte("data"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	if err := p.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	for _, vol := range []string{"v1", "v2", "v3"} {
		if e, ok := store.Get(EntryRef{Owner: "o", Volume: vol, Path: "o/user/a"}); ok {
			t.Fatalf("physical file must not be attributed to %q (undeclared/ambiguous), got %+v", vol, e)
		}
	}
	// 遗留记录本身按「物理缺失」清除（所在盘已被扫描）。
	if _, ok := store.Get(EntryRef{Owner: "o", Volume: "v3", Path: "o/user/other"}); ok {
		t.Fatal("stale record on a scanned disk must be pruned")
	}
}

// TestRecountUsageKeepsPending 锁定记账重算必须计入在途预留：`accounted` 的语义含预留，
// 若重算时把 pending 抹掉，选盘器看到的 Used 偏小 ⇒ 同一块盘被超卖。
func TestRecountUsageKeepsPending(t *testing.T) {
	t.Parallel()
	p, _, _, _ := newInternalRebuildPool(t, "v")
	ref := EntryRef{Owner: "o", Volume: "v", Path: "o/user/pending"}
	h, err := p.BeginWrite(ref, 200<<10)
	if err != nil {
		t.Fatalf("BeginWrite: %v", err)
	}
	t.Cleanup(h.Abort)

	p.recountUsage()

	// 盘上限 1 MiB，预留已占 200 KiB ⇒ 再要 900 KiB 必须被拒（若预留被抹掉则会成功）。
	if rerr := p.Reserve(900 << 10); !errors.Is(rerr, ErrNoStorage) {
		t.Fatalf("recount must keep pending reservations, Reserve(900KiB) = %v", rerr)
	}
	if rerr := p.Reserve(800 << 10); rerr != nil {
		t.Fatalf("recount must account exactly the reserved bytes, Reserve(800KiB) = %v", rerr)
	}
}

// TestStateTempPrefixScopesByPool 锁定状态库临时文件前缀的「按池区分」：安全短名直接嵌入，
// 过长/含非安全字符退化为稳定哈希；两个池的前缀不得相同（否则重建清理会波及对方）。
func TestStateTempPrefixScopesByPool(t *testing.T) {
	t.Parallel()
	safe := stateTempPrefix(filepath.Join("dir", "default.json"))
	if safe != ".cache-state-default-" {
		t.Fatalf("safe tag must be embedded, got %q", safe)
	}
	long := stateTempPrefix(filepath.Join("dir", strings.Repeat("p", 100)+".json"))
	if len(long) > len(stateTempBase)+stateTempTagMaxLen+2 {
		t.Fatalf("long tag must fall back to a short hash, got %q", long)
	}
	unsafe := stateTempPrefix(filepath.Join("dir", "a*b c.json"))
	if strings.ContainsAny(unsafe[len(stateTempBase):], "* ") {
		t.Fatalf("unsafe chars must not leak into the temp prefix, got %q", unsafe)
	}
	// 不同池文件名 ⇒ 不同前缀（同一目录多池共存时清理互不波及）。
	if a, b := stateTempPrefix("x/pool-a.json"), stateTempPrefix("x/pool-b.json"); a == b {
		t.Fatalf("distinct pools must get distinct temp prefixes, both %q", a)
	}
	// 哈希退化是确定性的（同一路径每次同值）。
	if long != stateTempPrefix(filepath.Join("dir", strings.Repeat("p", 100)+".json")) {
		t.Fatal("hash fallback must be deterministic")
	}
}

// TestRebuild_PrefixRelationDoesNotCrossDelete 锁定清理边界的**前缀关系**情形：池名成前缀
// 关系（`cache` 与 `cache-2`）时，一个池的 Rebuild 不得删掉另一个池的临时文件。
// 保证来自 tag 禁止含 `-`（命中即退化哈希），因此两个前缀永不互相包含。
func TestRebuild_PrefixRelationDoesNotCrossDelete(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	mk := func(name string) (*Pool, string) {
		root := filepath.Join(base, name, "disk")
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatalf("MkdirAll(%q): %v", root, err)
		}
		statePath := filepath.Join(base, "meta", name+".json")
		store, err := OpenStore(statePath)
		if err != nil {
			t.Fatalf("OpenStore(%q): %v", name, err)
		}
		p, err := Open(Config{
			Storages:      []Storage{{Index: 0, Root: root, MaxBytes: 1 << 20}},
			Store:         store,
			Watermark:     1,
			MaxEntryBytes: 1 << 20,
			Volumes:       []string{name},
		})
		if err != nil {
			t.Fatalf("Open(%q): %v", name, err)
		}
		t.Cleanup(func() {
			if cerr := p.Close(); cerr != nil {
				t.Errorf("Close(%q): %v", name, cerr)
			}
		})
		return p, statePath
	}
	short, shortState := mk("cache")
	_, longState := mk("cache-2")

	metaDir := filepath.Dir(shortState)
	if err := os.MkdirAll(metaDir, 0o700); err != nil {
		t.Fatalf("MkdirAll(meta): %v", err)
	}
	shortPrefix := stateTempPrefix(shortState)
	longPrefix := stateTempPrefix(longState)
	if strings.HasPrefix(longPrefix, shortPrefix) || strings.HasPrefix(shortPrefix, longPrefix) {
		t.Fatalf("pool prefixes must not contain each other: %q vs %q", shortPrefix, longPrefix)
	}
	shortTemp := filepath.Join(filepath.Dir(shortState), shortPrefix+"aaaaaaaaaa"+stateTempSuffix)
	longTemp := filepath.Join(filepath.Dir(longState), longPrefix+"bbbbbbbbbb"+stateTempSuffix)
	for _, f := range []string{shortTemp, longTemp} {
		if err := os.WriteFile(f, []byte("{}"), 0o600); err != nil {
			t.Fatalf("WriteFile(%q): %v", f, err)
		}
	}

	if err := short.Rebuild(); err != nil {
		t.Fatalf("Rebuild(cache): %v", err)
	}
	if _, err := os.Lstat(shortTemp); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("own temp must be removed, err=%v", err)
	}
	if _, err := os.Lstat(longTemp); err != nil {
		t.Fatalf("the other pool's temp must survive a prefix-related pool's rebuild: %v", err)
	}
}

// TestRebuild_RejectsWriteHandleCommit 锁定 WriteHandle.Commit 在重建期的拒绝：句柄在重建
// 开始前创建（BeginWrite 已成功），重建进行中提交必须返回 ErrRebuilding 且不消费句柄
// （中间文件与预留仍由 Abort 释放）。
func TestRebuild_RejectsWriteHandleCommit(t *testing.T) {
	t.Parallel()
	p, _, _, _ := newInternalRebuildPool(t, "v")
	ref := EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	h, err := p.BeginWrite(ref, 4)
	if err != nil {
		t.Fatalf("BeginWrite: %v", err)
	}
	t.Cleanup(h.Abort)
	if _, werr := h.Write([]byte("data")); werr != nil {
		t.Fatalf("Write: %v", werr)
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	p.rebuildHook = func() {
		close(entered)
		<-release
	}
	done := make(chan error, 1)
	go func() { done <- p.Rebuild() }()
	<-entered

	if cerr := h.Commit(4, StateClean); !errors.Is(cerr, ErrRebuilding) {
		t.Fatalf("WriteHandle.Commit during rebuild = %v, want ErrRebuilding", cerr)
	}
	close(release)
	if rerr := <-done; rerr != nil {
		t.Fatalf("Rebuild: %v", rerr)
	}
	// 句柄未被消费：仍在写盘阶段，Abort 必须能正常清理（Cleanup 会再兜底一次）。
	h.Abort()
	if _, ok := p.Lookup(ref); ok {
		t.Fatal("an aborted handle must not leave an entry")
	}
}
