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
	full := filepath.Join(root, "o", "user", "a")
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
	full := filepath.Join(root, "o", "user", "a")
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
