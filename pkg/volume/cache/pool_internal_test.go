// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestWriteHandle_CommitFailsWhenRenameFails 覆盖 Commit 的 **rename 失败**分支：
// 注入 rename 失败后提交必须报错、删中间文件、不留记录、释放预留。以实例字段注入
// （非包级变量）保证与其它并行用例互不影响。
func TestWriteHandle_CommitFailsWhenRenameFails(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "snapshot.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	p, err := Open(Config{
		Storages:      []Storage{{Index: 0, Root: filepath.Join(dir, "disk"), MaxBytes: 1 << 20}},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: 1 << 20,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })

	ref := EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	h, err := p.BeginWrite(ref, 3)
	if err != nil {
		t.Fatalf("BeginWrite: %v", err)
	}
	if _, werr := h.Write([]byte("abc")); werr != nil {
		t.Fatalf("Write: %v", werr)
	}
	h.renameFn = func(string, string) error { return errors.New("injected rename failure") }
	if cerr := h.Commit(3, StateClean); cerr == nil {
		t.Fatal("commit must report the rename failure")
	}
	left, gerr := filepath.Glob(filepath.Join(dir, "disk", stagingNamespace, "o", "user", "*.tmp"))
	if gerr != nil {
		t.Fatalf("glob staging: %v", gerr)
	}
	if len(left) != 0 {
		t.Fatalf("staging must be removed when rename fails, left=%v", left)
	}
	if _, ok := p.Lookup(ref); ok {
		t.Fatal("no entry must be recorded")
	}
	// 预留必须已释放：同一盘可再次容纳等量写入。句柄必须关闭，否则 TempDir 清理在
	// Windows 上会因子句柄占用而失败（Abort 幂等，可安全重复调用）。
	h2, berr := p.BeginWrite(ref, 3)
	if berr != nil {
		t.Fatalf("reservation must be released: %v", berr)
	}
	t.Cleanup(h2.Abort)
}

// TestWriteHandle_CommitFailsWhenStagingFileUnusable 覆盖 Commit 的 I/O 失败分支：
// 中间文件句柄已被关闭（模拟 fsync/close 失败）时提交必须失败、清理中间文件并释放预留。
//
// 放在包内测试：需要把句柄内部的 staging 文件关掉来注入 Sync 错误（公开 API 不暴露该句柄）。
func TestWriteHandle_CommitFailsWhenStagingFileUnusable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "snapshot.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	p, err := Open(Config{
		Storages:      []Storage{{Index: 0, Root: filepath.Join(dir, "disk"), MaxBytes: 1 << 20}},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: 1 << 20,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })

	ref := EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	h, err := p.BeginWrite(ref, 3)
	if err != nil {
		t.Fatalf("BeginWrite: %v", err)
	}
	if _, werr := h.Write([]byte("abc")); werr != nil {
		t.Fatalf("Write: %v", werr)
	}
	h.mu.Lock()
	if cerr := h.file.Close(); cerr != nil {
		t.Fatalf("close staging file: %v", cerr)
	}
	h.mu.Unlock()

	if cerr := h.Commit(3, StateClean); cerr == nil {
		t.Fatal("commit must fail when the staging file cannot be synced/closed")
	}
	// 中间文件必须被清理，且不得记录条目。
	left, gerr := filepath.Glob(filepath.Join(dir, "disk", stagingNamespace, "o", "user", "*.tmp"))
	if gerr != nil {
		t.Fatalf("glob staging: %v", gerr)
	}
	if len(left) != 0 {
		t.Fatalf("staging must be removed after failed commit, left=%v", left)
	}
	if _, ok := p.Lookup(ref); ok {
		t.Fatal("no entry must be recorded")
	}
	// 预留必须已释放：同一盘可再次容纳等量写入。句柄必须关闭，否则 TempDir 清理在
	// Windows 上会因子句柄占用而失败（Abort 幂等，可安全重复调用）。
	h2, berr := p.BeginWrite(ref, 3)
	if berr != nil {
		t.Fatalf("reservation must be released: %v", berr)
	}
	t.Cleanup(h2.Abort)
}

// TestWriteHandle_CommitKeepsFileWhenPoolClosed 覆盖「池已关闭时提交」的语义：Close 会关闭
// 盘根句柄，本次写入无法再落盘/转正 ⇒ Commit 明确返回 ErrPoolClosed、不产生条目记录，
// 已写内容留在中间文件里（由下次启动重建清理，绝不当成完整条目登记）。
func TestWriteHandle_CommitKeepsFileWhenPoolClosed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "snapshot.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	p, err := Open(Config{
		Storages:      []Storage{{Index: 0, Root: filepath.Join(dir, "disk"), MaxBytes: 1 << 20}},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: 1 << 20,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	ref := EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	h, err := p.BeginWrite(ref, 3)
	if err != nil {
		t.Fatalf("BeginWrite: %v", err)
	}
	if _, werr := h.Write([]byte("abc")); werr != nil {
		t.Fatalf("Write: %v", werr)
	}
	if cerr := p.Close(); cerr != nil {
		t.Fatalf("Close: %v", cerr)
	}
	if cerr := h.Commit(3, StateClean); !errors.Is(cerr, ErrPoolClosed) {
		t.Fatalf("commit after close must report ErrPoolClosed, got %v", cerr)
	}
	// 不得转正为完整条目：最终路径不存在，状态库也没有记录。
	final := filepath.Join(dir, "disk", filepath.FromSlash(ref.LocalName()))
	if _, rerr := os.Lstat(final); !errors.Is(rerr, os.ErrNotExist) {
		t.Fatalf("提交失败不得留下完整条目文件: %v", rerr)
	}
	if _, ok := store.Get(ref); ok {
		t.Fatal("提交失败不得登记条目")
	}
}

// TestPool_CloseClosesRootHandles 锁定 Pool.Close 关闭全部盘根句柄：不依赖 os.Root 的 GC 最终化
// 时机（回收不确定），不关会让 Windows 上 TempDir 清理失败（参考 pkg/files/dirs_test.go）。
// 关闭后经句柄的 IO 返回 os.ErrClosed（干净错误，不 panic）。
func TestPool_CloseClosesRootHandles(t *testing.T) {
	t.Parallel()
	p, _, _, _ := newInternalRebuildPool(t, "v")
	root, ok := p.roots[0]
	if !ok {
		t.Fatal("前置：盘 0 必须已打开根句柄")
	}
	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, lerr := root.h.Lstat("."); !errors.Is(lerr, os.ErrClosed) {
		t.Fatalf("Close 必须关闭根句柄：Lstat err = %v，期望 os.ErrClosed", lerr)
	}
	if _, lerr := p.roots[0].h.Lstat("."); !errors.Is(lerr, os.ErrClosed) {
		t.Fatalf("第二次探测同样应为 ErrClosed: %v", lerr)
	}
}

// TestOpen_IgnoresEntriesOnUnknownStorages 覆盖 seedAccounting 的「条目指向池外盘」分支：
// 这类条目不计入任何盘的已用字节（否则记账会被凭空放大）。
func TestOpen_IgnoresEntriesOnUnknownStorages(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	statePath := filepath.Join(dir, "snapshot.json")
	store, err := OpenStore(statePath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	// 直接构造一条指向盘 9（池中不存在）的记录。
	if perr := store.Put(Entry{Owner: "o", Volume: "v", Path: "o/user/ghost", Size: 100, State: StateClean, Storage: 9}); perr != nil {
		t.Fatalf("Put: %v", perr)
	}
	p, err := Open(Config{
		Storages:      []Storage{{Index: 0, Root: filepath.Join(dir, "disk"), MaxBytes: 100}},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: 1 << 20,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	// 盘 0 的占用必须仍为 0：100 字节的完整额度可用。
	if rerr := p.Reserve(100); rerr != nil {
		t.Fatalf("unknown-storage entries must not consume disk 0 budget: %v", rerr)
	}
}
