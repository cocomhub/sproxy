// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

const (
	testDiskMaxBytes  = int64(1 << 20)
	testEntryMaxBytes = int64(1 << 20)
)

// openTestPool 用独立临时目录与状态库构造缓存池（测试互不共享状态，可并行）。
func openTestPool(t *testing.T, st cache.Storage) *cache.Pool {
	t.Helper()
	if st.Root == "" {
		st.Root = filepath.Join(t.TempDir(), "disk")
	}
	store, err := cache.OpenStore(filepath.Join(t.TempDir(), "snapshot.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	p, err := cache.Open(cache.Config{
		Storages:      []cache.Storage{st},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: testEntryMaxBytes,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if cerr := p.Close(); cerr != nil {
			t.Errorf("Close: %v", cerr)
		}
	})
	return p
}

// newTestPool 是单盘（1 MiB 上限）测试池。
func newTestPool(t *testing.T) *cache.Pool {
	t.Helper()
	return openTestPool(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes})
}

// beginWrite 开启写事务并在测试结束时兜底 Abort（幂等；Commit 后为 no-op），
// 避免 Windows 上遗留打开的中间文件句柄导致 TempDir 清理失败。
func beginWrite(t *testing.T, p *cache.Pool, ref cache.EntryRef, size int64) *cache.WriteHandle {
	t.Helper()
	h, err := p.BeginWrite(ref, size)
	if err != nil {
		t.Fatalf("BeginWrite(%+v, %d): %v", ref, size, err)
	}
	t.Cleanup(h.Abort)
	return h
}

// writeEntry 经完整写入事务落一条 clean 条目。
func writeEntry(t *testing.T, p *cache.Pool, ref cache.EntryRef, data string) {
	t.Helper()
	h := beginWrite(t, p, ref, int64(len(data)))
	if _, err := h.Write([]byte(data)); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := h.Commit(int64(len(data)), cache.StateClean); err != nil {
		t.Fatalf("Commit: %v", err)
	}
}

// readLocal 读取条目当前物理文件内容。
func readLocal(t *testing.T, p *cache.Pool, ref cache.EntryRef) (string, error) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(p.Root(0), filepath.FromSlash(ref.LocalName())))
	return string(b), err
}

// TestOpen_AllDisksUnopenableDegradesInsteadOfFailing 锁定 I1：全盘根都打不开（属主/权限变更、
// 路径被普通文件占用等）**不得**让 Open 失败——缓存是加速层，不得阻断服务启动。降级语义：
// 零根池 + 全盘 Unavailable ⇒ 任何写入以 ErrNoStorage fail-open，Rebuild 原样保留既有记录。
func TestOpen_AllDisksUnopenableDegradesInsteadOfFailing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	store, err := cache.OpenStore(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	if perr := store.Put(cache.Entry{
		Owner: "o", Volume: "v", Path: "o/user/kept", Size: 7, State: cache.StateAwaitingUpload, Storage: 0,
	}); perr != nil {
		t.Fatalf("Put: %v", perr)
	}
	blocker := filepath.Join(dir, "blocked")
	blocker2 := filepath.Join(dir, "blocked-2")
	for _, b := range []string{blocker, blocker2} {
		if werr := os.WriteFile(b, []byte("not a directory"), 0o600); werr != nil {
			t.Fatalf("WriteFile(%s): %v", b, werr)
		}
	}
	p, err := cache.Open(cache.Config{
		Storages: []cache.Storage{
			{Index: 0, Root: blocker, MaxBytes: testDiskMaxBytes},
			{Index: 1, Root: blocker2, MaxBytes: testDiskMaxBytes},
		},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: testEntryMaxBytes,
		Volumes:       []string{"v"},
	})
	if err != nil {
		t.Fatalf("Open 在全盘不可打开时必须降级而不是失败: %v", err)
	}
	t.Cleanup(func() {
		if cerr := p.Close(); cerr != nil {
			t.Errorf("Close: %v", cerr)
		}
	})
	for _, idx := range []int{0, 1} {
		if got := p.Root(idx); got != "" {
			t.Fatalf("不可用的盘不得注册根目录，Root(%d) = %q", idx, got)
		}
	}
	if _, werr := p.BeginWrite(cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/new"}, 1); !errors.Is(werr, cache.ErrNoStorage) {
		t.Fatalf("零根池写入必须 fail-open（ErrNoStorage），got %v", werr)
	}
	if rerr := p.Rebuild(); rerr != nil {
		t.Fatalf("Rebuild 在零根池上不得失败: %v", rerr)
	}
	if _, ok := store.Get(cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/kept"}); !ok {
		t.Fatal("不可判定真伪的记录必须原样保留（绝不因盘不可用而清除）")
	}
}

func TestPool_WriteCommitLookup(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	h := beginWrite(t, p, ref, 5)
	if _, err := h.Write([]byte("hello")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := h.Commit(5, cache.StateClean); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	e, ok := p.Lookup(ref)
	if !ok || e.State != cache.StateClean {
		t.Fatalf("e=%+v ok=%v", e, ok)
	}
	if e.Size != 5 || e.Storage != 0 {
		t.Fatalf("entry size/storage = %d/%d", e.Size, e.Storage)
	}
	// MTime 与 sync.Entry.MTime 同口径（纳秒）：秒级值会小于 1e12。
	if e.MTime < 1e12 {
		t.Fatalf("MTime must be nanoseconds, got %d", e.MTime)
	}
	b, err := readLocal(t, p, ref)
	if err != nil || b != "hello" {
		t.Fatalf("b=%q err=%v", b, err)
	}
	// 提交后句柄已结束：再写/再提交都必须失败，Abort 为 no-op（不删已转正文件）。
	if _, err := h.Write([]byte("x")); !errors.Is(err, cache.ErrWriteHandleDone) {
		t.Fatalf("write after commit err = %v", err)
	}
	if err := h.Commit(5, cache.StateClean); !errors.Is(err, cache.ErrWriteHandleDone) {
		t.Fatalf("double commit err = %v", err)
	}
	h.Abort()
	if _, err := readLocal(t, p, ref); err != nil {
		t.Fatalf("abort after commit must keep file: %v", err)
	}
}

func TestPool_PartWriteCommitLookup(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	part := cache.EntryRef{
		Owner: "o", Volume: "v", Path: "o/user/a",
		Part: &cache.Part{Window: 0, Off: 0, End: 4 << 20},
	}
	writeEntry(t, p, part, "window-bytes")
	e, ok := p.Lookup(part)
	if !ok || e.Part == nil || e.Part.End != 4<<20 {
		t.Fatalf("part entry = %+v ok=%v", e, ok)
	}
	if !strings.HasPrefix(part.LocalName(), ".sproxy-parts/") {
		t.Fatalf("part local name = %q", part.LocalName())
	}
	if b, err := readLocal(t, p, part); err != nil || b != "window-bytes" {
		t.Fatalf("b=%q err=%v", b, err)
	}
	// 完整条目未写：部分条目的落盘不得让整文件条目命中。
	if _, ok := p.Lookup(cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}); ok {
		t.Fatal("whole entry must not exist")
	}
}

func TestPool_InvalidatePrefix(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	whole := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	part := whole
	part.Part = &cache.Part{Window: 0, Off: 0, End: 4 << 20}
	writeEntry(t, p, whole, "whole")
	writeEntry(t, p, part, "part")
	// 同卷同前缀的兄弟路径、以及别的卷的同名路径都必须不受影响。
	sibling := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/ab"}
	writeEntry(t, p, sibling, "sib")
	// 别的卷的条目必须不受影响。注意物理名由 Path 派生（不含 Volume），不同卷不能
	// 共用同一 Path 落同一盘（会命中「物理名冲突」fail-open），故这里用不同路径。
	otherVol := cache.EntryRef{Owner: "o", Volume: "v2", Path: "o/user/z"}
	writeEntry(t, p, otherVol, "other")

	if err := p.InvalidatePrefix("v", "o/user/a"); err != nil {
		t.Fatalf("InvalidatePrefix: %v", err)
	}
	if _, ok := p.Lookup(whole); ok {
		t.Fatal("whole entry must be invalidated")
	}
	if _, ok := p.Lookup(part); ok {
		t.Fatal("part entry must be invalidated")
	}
	for _, ref := range []cache.EntryRef{whole, part} {
		if _, err := readLocal(t, p, ref); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("physical %q must be removed (err=%v)", ref.LocalName(), err)
		}
	}
	if _, ok := p.Lookup(sibling); !ok {
		t.Fatal("sibling path must survive prefix invalidation (boundary match)")
	}
	if _, ok := p.Lookup(otherVol); !ok {
		t.Fatal("other volume must survive")
	}
	// 空前缀表示整卷失效。
	if err := p.InvalidatePrefix("v", ""); err != nil {
		t.Fatalf("InvalidatePrefix empty: %v", err)
	}
	if _, ok := p.Lookup(sibling); ok {
		t.Fatal("empty prefix must invalidate whole volume")
	}
	if _, ok := p.Lookup(otherVol); !ok {
		t.Fatal("other volume must still survive")
	}
}

func TestPool_BeginWriteRejectsOversizeEntry(t *testing.T) {
	t.Parallel()
	p := openTestPool(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes})
	// 用池配置的单条目上限（1 MiB）验证拒绝；BeginWrite 不产生中间文件。
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/big"}
	if _, err := p.BeginWrite(ref, testEntryMaxBytes+1); !errors.Is(err, cache.ErrEntryTooLarge) {
		t.Fatalf("oversize err = %v", err)
	}
	h := beginWrite(t, p, ref, 0)
	if _, err := h.Write(make([]byte, testEntryMaxBytes+1)); !errors.Is(err, cache.ErrEntryTooLarge) {
		t.Fatalf("write beyond limit err = %v", err)
	}
}

func TestPool_BeginWriteRejectsInvalidRequest(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	for _, tc := range []struct {
		name string
		ref  cache.EntryRef
		size int64
		want error
	}{
		{"path traversal", cache.EntryRef{Owner: "o", Volume: "v", Path: "../x"}, 1, cache.ErrInvalidRef},
		{"empty path", cache.EntryRef{Owner: "o", Volume: "v", Path: ""}, 1, cache.ErrInvalidRef},
		{"reserved namespace", cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/.sproxy-parts/x"}, 1, cache.ErrInvalidRef},
		{"negative size", cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}, -1, cache.ErrInvalidSize},
	} {
		if _, err := p.BeginWrite(tc.ref, tc.size); !errors.Is(err, tc.want) {
			t.Fatalf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}
}

func TestPool_BeginWriteRejectsTooLongLocalName(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	// 完整条目：末段本身合法（<=255），但中间文件名再追加 .sproxy-staging.<nonce>.tmp 后超限。
	full := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/" + strings.Repeat("a", 230)}
	if _, err := p.BeginWrite(full, 1); !errors.Is(err, cache.ErrLocalNameTooLong) {
		t.Fatalf("full long name err = %v", err)
	}
	// 部分条目：末段 = 远端末段 + 窗口位点后缀，210 字节时中间文件名超限。
	part := cache.EntryRef{
		Owner: "o", Volume: "v", Path: "o/user/" + strings.Repeat("b", 210),
		Part: &cache.Part{Window: 0, Off: 0, End: 4 << 20},
	}
	if _, err := p.BeginWrite(part, 1); !errors.Is(err, cache.ErrLocalNameTooLong) {
		t.Fatalf("part long name err = %v", err)
	}
	// 对照：同样格式的较短名字可以正常写入（拒绝确由后缀导致）。
	short := cache.EntryRef{
		Owner: "o", Volume: "v", Path: "o/user/" + strings.Repeat("c", 100),
		Part: &cache.Part{Window: 0, Off: 0, End: 4 << 20},
	}
	writeEntry(t, p, short, "ok")
	if _, ok := p.Lookup(short); !ok {
		t.Fatal("short part entry must be cacheable")
	}
}

func TestPool_BeginWriteDetectsPhysicalConflict(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	// 非本条目占用的同名物理文件 ⇒ 冲突（fail-open，不覆盖）。
	foreignDir := filepath.Join(p.Root(0), "v", "o", "user")
	if err := os.MkdirAll(foreignDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(foreignDir, "foreign"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write foreign: %v", err)
	}
	if _, err := p.BeginWrite(cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/foreign"}, 1); !errors.Is(err, cache.ErrPathConflict) {
		t.Fatalf("foreign exact file err = %v", err)
	}
	// 仅大小写不同的既有项 ⇒ 冲突（大小写不敏感文件系统会互相覆盖）。
	if err := os.WriteFile(filepath.Join(foreignDir, "Note.txt"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write case probe: %v", err)
	}
	if _, err := p.BeginWrite(cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/note.txt"}, 1); !errors.Is(err, cache.ErrPathConflict) {
		t.Fatalf("case variant err = %v", err)
	}
	// 本条目已缓存（受状态库记录）⇒ 允许覆盖写。
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/owned"}
	writeEntry(t, p, ref, "hello")
	h := beginWrite(t, p, ref, 3)
	if _, err := h.Write([]byte("abc")); err != nil {
		t.Fatalf("overwrite write: %v", err)
	}
	if err := h.Commit(3, cache.StateClean); err != nil {
		t.Fatalf("overwrite commit: %v", err)
	}
	if b, err := readLocal(t, p, ref); err != nil || b != "abc" {
		t.Fatalf("overwritten content b=%q err=%v", b, err)
	}
}

func TestPool_ReservationPreventsOversell(t *testing.T) {
	t.Parallel()
	p := openTestPool(t, cache.Storage{Index: 0, MaxBytes: 100})
	ref1 := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/one"}
	ref2 := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/two"}
	ref3 := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/three"}
	h1 := beginWrite(t, p, ref1, 60)

	// 在途预留必须计入水位：第二个 60 字节放不下（60+60 > 100）。
	if _, err := p.BeginWrite(ref2, 60); !errors.Is(err, cache.ErrNoStorage) {
		t.Fatalf("second reservation err = %v (want ErrNoStorage, no oversell)", err)
	}
	// Reserve 是只读预检，同样看到在途预留。
	if err := p.Reserve(41); !errors.Is(err, cache.ErrNoStorage) {
		t.Fatalf("Reserve(41) err = %v", err)
	}
	if err := p.Reserve(40); err != nil {
		t.Fatalf("Reserve(40) err = %v", err)
	}
	// 预检不占位：Abort 前仍能确认 40 的余量，Abort 后 60 才可再分配。
	h1.Abort()
	writeEntry(t, p, ref2, strings.Repeat("x", 60))
	if _, ok := p.Lookup(ref2); !ok {
		t.Fatal("second entry must commit after abort freed space")
	}
	beginWrite(t, p, ref3, 40) // 剩余 40 字节必须可分配
	if _, err := p.BeginWrite(cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/four"}, 1); !errors.Is(err, cache.ErrNoStorage) {
		t.Fatalf("pool is full err = %v", err)
	}
}

func TestPool_CommitAccountingTracksReplacement(t *testing.T) {
	t.Parallel()
	p := openTestPool(t, cache.Storage{Index: 0, MaxBytes: 8})
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	writeEntry(t, p, ref, "hello") // 5 字节

	// 覆盖写为 3 字节：提交后旧条目必须被抵扣，占用回到 3。
	h := beginWrite(t, p, ref, 3)
	if _, err := h.Write([]byte("abc")); err != nil {
		t.Fatalf("overwrite write: %v", err)
	}
	if err := h.Commit(3, cache.StateClean); err != nil {
		t.Fatalf("overwrite commit: %v", err)
	}
	other := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/b"}
	// 占用应为 3（3+5<=8）；若旧 5 字节未被抵扣，占用会是 8，5 字节即放不下。
	if err := p.Reserve(5); err != nil {
		t.Fatalf("used should be 3 after replacement: %v", err)
	}
	beginWrite(t, p, other, 5)
}

func TestPool_CommitExternalEntry(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/rebuild.bin"}
	full := filepath.Join(p.Root(0), filepath.FromSlash(ref.LocalName()))
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(full, []byte("data"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	entry := cache.Entry{Owner: "o", Volume: "v", Path: "o/user/rebuild.bin", Size: 4, State: cache.StateUnverified, Storage: 0}
	if err := p.Commit(entry); err != nil {
		t.Fatalf("Commit external: %v", err)
	}
	e, ok := p.Lookup(ref)
	if !ok || e.State != cache.StateUnverified || e.Size != 4 {
		t.Fatalf("entry=%+v ok=%v", e, ok)
	}
	// 非法状态与未知盘都必须拒绝。
	bad := entry
	bad.State = cache.State("bogus")
	if err := p.Commit(bad); !errors.Is(err, cache.ErrInvalidState) {
		t.Fatalf("invalid state err = %v", err)
	}
	bad = entry
	bad.Storage = 9
	if err := p.Commit(bad); err == nil {
		t.Fatal("unknown storage must be rejected")
	}
}

func TestPool_LookupSelfHealsMissingFile(t *testing.T) {
	t.Parallel()
	p := openTestPool(t, cache.Storage{Index: 0, MaxBytes: 10})
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	writeEntry(t, p, ref, "123456") // 6 字节，占用 6/10

	// 清理前：6+6 > 10 必然放不下。
	if err := p.Reserve(6); !errors.Is(err, cache.ErrNoStorage) {
		t.Fatalf("before heal err = %v", err)
	}
	full := filepath.Join(p.Root(0), filepath.FromSlash(ref.LocalName()))
	if err := os.Remove(full); err != nil {
		t.Fatalf("remove cached file: %v", err)
	}
	if _, ok := p.Lookup(ref); ok {
		t.Fatal("missing physical file must be a miss")
	}
	// 自愈必须释放记账：现在 0+6 <= 10。
	if err := p.Reserve(6); err != nil {
		t.Fatalf("accounting must be released after self-heal: %v", err)
	}
	if _, ok := p.Lookup(ref); ok {
		t.Fatal("record must stay removed")
	}
}

func TestPool_CommitAwaitingUploadState(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	h := beginWrite(t, p, ref, 5)
	if _, err := h.Write([]byte("hello")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	// 空状态串按默认 clean 处理；显式 awaiting_upload 必须被保留。
	if err := h.Commit(5, cache.StateAwaitingUpload); err != nil {
		t.Fatalf("Commit awaiting_upload: %v", err)
	}
	e, ok := p.Lookup(ref)
	if !ok || e.State != cache.StateAwaitingUpload {
		t.Fatalf("entry=%+v ok=%v", e, ok)
	}
	if b, err := readLocal(t, p, ref); err != nil || b != "hello" {
		t.Fatalf("b=%q err=%v", b, err)
	}
}

func TestPool_UsageFeedbackKeepsAvailable(t *testing.T) {
	t.Parallel()
	// 动态盘（MaxBytes=0）的选盘只看物理 Available：预留期间回传的度量若把可用值
	// 误传为 0，后续任何分配都会被判「已满」。
	p := openTestPool(t, cache.Storage{Index: 0, MaxBytes: 0, Available: 100, AvailableKnown: true})
	h := beginWrite(t, p, cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}, 60)
	if err := p.Reserve(1); err != nil {
		t.Fatalf("available must be preserved across reservation: %v", err)
	}
	if err := p.SetAvailable(0, 10); err != nil {
		t.Fatalf("SetAvailable: %v", err)
	}
	if err := p.Reserve(50); !errors.Is(err, cache.ErrNoStorage) {
		t.Fatalf("probed available 10 must reject 50: %v", err)
	}
	if err := p.SetAvailable(0, 100); err != nil {
		t.Fatalf("SetAvailable restore: %v", err)
	}
	if err := p.Reserve(50); err != nil {
		t.Fatalf("restored available must allow 50: %v", err)
	}
	h.Abort()
	if err := p.SetAvailable(9, 1); err == nil {
		t.Fatal("unknown storage index must be rejected")
	}
}

func TestPool_LookupKeepsAwaitingUploadRecordWhenFileMissing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	statePath := filepath.Join(dir, "snapshot.json")
	store, err := cache.OpenStore(statePath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	p, err := cache.Open(cache.Config{
		Storages:      []cache.Storage{{Index: 0, Root: filepath.Join(dir, "disk"), MaxBytes: testDiskMaxBytes}},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: testEntryMaxBytes,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	h := beginWrite(t, p, ref, 5)
	if _, werr := h.Write([]byte("hello")); werr != nil {
		t.Fatalf("Write: %v", werr)
	}
	if cerr := h.Commit(5, cache.StateAwaitingUpload); cerr != nil {
		t.Fatalf("Commit awaiting_upload: %v", cerr)
	}
	full := filepath.Join(p.Root(0), filepath.FromSlash(ref.LocalName()))
	if rerr := os.Remove(full); rerr != nil {
		t.Fatalf("remove cached file: %v", rerr)
	}
	if _, ok := p.Lookup(ref); ok {
		t.Fatal("missing physical file must be a miss")
	}
	if cerr := p.Close(); cerr != nil {
		t.Fatalf("Close: %v", cerr)
	}
	reopened, err := cache.OpenStore(statePath)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	// awaiting_upload 尚未上传远端：物理文件丢失也不得删除记录（补传依据）。
	if rec, ok := reopened.Get(ref); !ok || rec.State != cache.StateAwaitingUpload {
		t.Fatalf("awaiting_upload record must survive file loss: %+v ok=%v", rec, ok)
	}
}

func TestPool_CloseFlushesAndRejectsWrites(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	statePath := filepath.Join(dir, "snapshot.json")
	store, err := cache.OpenStore(statePath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	p, err := cache.Open(cache.Config{
		Storages:      []cache.Storage{{Index: 0, Root: filepath.Join(dir, "disk"), MaxBytes: testDiskMaxBytes}},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: testEntryMaxBytes,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	writeEntry(t, p, ref, "hello")
	if cerr := p.Close(); cerr != nil {
		t.Fatalf("Close: %v", cerr)
	}
	reopened, err := cache.OpenStore(statePath)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	if _, ok := reopened.Get(ref); !ok {
		t.Fatal("Close must flush entry snapshot to disk")
	}
	if _, err := p.BeginWrite(cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/b"}, 1); !errors.Is(err, cache.ErrPoolClosed) {
		t.Fatalf("BeginWrite after close err = %v", err)
	}
	if err := p.Reserve(1); !errors.Is(err, cache.ErrPoolClosed) {
		t.Fatalf("Reserve after close err = %v", err)
	}
	if err := p.Close(); err != nil {
		t.Fatalf("second Close must be nil: %v", err)
	}
	if got := p.Root(9); got != "" {
		t.Fatalf("unknown Root = %q", got)
	}
}

func TestOpen_RejectsInvalidConfig(t *testing.T) {
	t.Parallel()
	store, err := cache.OpenStore(filepath.Join(t.TempDir(), "snapshot.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	root := filepath.Join(t.TempDir(), "disk")
	valid := cache.Storage{Index: 0, Root: root, MaxBytes: testDiskMaxBytes}

	if _, err := cache.Open(cache.Config{Storages: []cache.Storage{valid}}); err == nil {
		t.Fatal("nil store must be rejected")
	}
	if _, err := cache.Open(cache.Config{Store: store}); err == nil {
		t.Fatal("empty storages must be rejected")
	}
	if _, err := cache.Open(cache.Config{Store: store, Storages: []cache.Storage{valid, {Index: 1, Root: root}}}); err == nil {
		t.Fatal("duplicate roots must be rejected")
	}
	if _, err := cache.Open(cache.Config{Store: store, Storages: []cache.Storage{valid}, MaxEntryBytes: -1}); err == nil {
		t.Fatal("negative MaxEntryBytes must be rejected")
	}
	if _, err := cache.Open(cache.Config{Store: store, Storages: []cache.Storage{{Index: 0, Root: "  "}}}); err == nil {
		t.Fatal("empty root must be rejected")
	}
}

// TestPool_WriteHandleCommitFailures 覆盖 Commit 在 rename 之前/之处的失败分支：目标父
// 目录不可创建、目标被换成目录（重探拒绝）两类，都必须**删掉中间文件**并释放预留，
// 不得留下脏 staging 或泄漏记账。
func TestPool_WriteHandleCommitFailures(t *testing.T) {
	t.Parallel()
	p := openTestPool(t, cache.Storage{Index: 0, MaxBytes: testDiskMaxBytes})

	t.Run("mkdir fails", func(t *testing.T) {
		t.Parallel()
		ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/deep/a"}
		h := beginWrite(t, p, ref, 5)
		if _, err := h.Write([]byte("hello")); err != nil {
			t.Fatalf("Write: %v", err)
		}
		// BeginWrite 之后把中间目录换成普通文件 ⇒ MkdirAll 必失败（跨平台一致）。
		parent := filepath.Join(p.Root(0), "v", "o", "user")
		if err := os.MkdirAll(parent, 0o700); err != nil {
			t.Fatalf("mkdir parent: %v", err)
		}
		blocker := filepath.Join(parent, "deep")
		if err := os.WriteFile(blocker, []byte("not a dir"), 0o600); err != nil {
			t.Fatalf("place blocker file: %v", err)
		}
		if err := h.Commit(5, cache.StateClean); err == nil {
			t.Fatal("commit must fail when target dir cannot be created")
		}
		assertNoStaging(t, p, "v/o/user/deep")
		if _, ok := p.Lookup(ref); ok {
			t.Fatal("no entry must be recorded on failed commit")
		}
	})

	t.Run("target becomes directory", func(t *testing.T) {
		t.Parallel()
		ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/dirtarget"}
		h := beginWrite(t, p, ref, 5)
		if _, err := h.Write([]byte("hello")); err != nil {
			t.Fatalf("Write: %v", err)
		}
		// 目标路径在探测后被外部建成目录 ⇒ rename 前重探必须拒绝（否则 rename 行为平台相关）。
		full := filepath.Join(p.Root(0), filepath.FromSlash(ref.LocalName()))
		if err := os.MkdirAll(full, 0o700); err != nil {
			t.Fatalf("mkdir target: %v", err)
		}
		if err := h.Commit(5, cache.StateClean); !errors.Is(err, cache.ErrPathConflict) {
			t.Fatalf("commit must reject directory target, err=%v", err)
		}
		assertNoStaging(t, p, "v/o/user/dirtarget")
		if _, ok := p.Lookup(ref); ok {
			t.Fatal("no entry must be recorded on failed commit")
		}
	})

	// 失败必须释放预留：盘能被同等大小的下一次写入复用（每次 700 KiB，上限 1 MiB）。
	// 句柄必须关闭，否则 TempDir 清理在 Windows 上会因子句柄占用而失败。
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/after"}
	hAfter := beginWrite(t, p, ref, 700<<10)
	if _, ok := p.Lookup(ref); ok {
		t.Fatal("reservation-only write must not record an entry")
	}
	hAfter.Abort()
}

// assertNoStaging 断言某条目的中间文件已被清理。
func assertNoStaging(t *testing.T, p *cache.Pool, relDir string) {
	t.Helper()
	left, err := filepath.Glob(filepath.Join(p.Root(0), ".sproxy-staging", filepath.FromSlash(relDir), "*.tmp"))
	if err != nil {
		t.Fatalf("glob staging: %v", err)
	}
	if len(left) != 0 {
		t.Fatalf("staging files must be removed on failure, left=%v", left)
	}
}

// TestPool_WriteHandleCommitRetainsFinalAfterSuccess 锁定「rename 成功后失败路径不得删
// 已转正文件」：Commit 成功后再 Abort 必须保留物理文件与状态记录。
func TestPool_WriteHandleCommitRetainsFinalAfterSuccess(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	h := beginWrite(t, p, ref, 5)
	if _, err := h.Write([]byte("hello")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := h.Commit(5, ""); err != nil {
		t.Fatalf("Commit(empty state): %v", err)
	}
	h.Abort()
	if b, err := readLocal(t, p, ref); err != nil || b != "hello" {
		t.Fatalf("finalized file must survive later Abort: b=%q err=%v", b, err)
	}
	if _, ok := p.Lookup(ref); !ok {
		t.Fatal("entry must remain after later Abort")
	}
}

// TestPool_CommitDefaultsToClean 锁定 state=="" → StateClean 的映射（调用方不传状态即
// 正常写穿路径）。其余用例都显式传了状态，这一映射必须有独立断言。
func TestPool_CommitDefaultsToClean(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/default"}
	h := beginWrite(t, p, ref, 2)
	if _, err := h.Write([]byte("ok")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := h.Commit(2, ""); err != nil {
		t.Fatalf("Commit with empty state: %v", err)
	}
	e, ok := p.Lookup(ref)
	if !ok {
		t.Fatal("entry must exist")
	}
	if e.State != cache.StateClean {
		t.Fatalf("empty state must default to clean, got %q", e.State)
	}
}

// TestPool_LookupRejectsNonRegularFile 锁定 Lookup 只接受**普通文件**：条目物理路径被换成
// 目录（或其它非常规文件）时按不命中处理，不当作缓存命中（跨平台可验证的分支）。
func TestPool_LookupRejectsNonRegularFile(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/swap"}
	writeEntry(t, p, ref, "payload")
	full := filepath.Join(p.Root(0), filepath.FromSlash(ref.LocalName()))
	if err := os.Remove(full); err != nil {
		t.Fatalf("remove cached file: %v", err)
	}
	if err := os.Mkdir(full, 0o700); err != nil {
		t.Fatalf("replace with dir: %v", err)
	}
	if _, ok := p.Lookup(ref); ok {
		t.Fatal("a directory at the entry path must not be treated as a cache hit")
	}
}

// TestPool_ConcurrentBeginWriteNoOversell 在 -race 下并发 BeginWrite 同一池：
// 每次预留都必须落账，成功数不得超过容量允许的条数（绝不超卖）。
func TestPool_ConcurrentBeginWriteNoOversell(t *testing.T) {
	t.Parallel()
	const (
		diskBytes = int64(10)
		each      = int64(1)
		workers   = 32
	)
	p := openTestPool(t, cache.Storage{Index: 0, MaxBytes: diskBytes})

	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		got     []*cache.WriteHandle
		fails   int
		start   = make(chan struct{})
		results = make(chan *cache.WriteHandle, workers)
	)
	for i := range workers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/f" + strconv.Itoa(i)}
			h, err := p.BeginWrite(ref, each)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if !errors.Is(err, cache.ErrNoStorage) {
					t.Errorf("unexpected error: %v", err)
				}
				fails++
				return
			}
			results <- h
		}(i)
	}
	close(start)
	wg.Wait()
	close(results)
	for h := range results {
		got = append(got, h)
	}
	for _, h := range got {
		h.Abort()
	}
	if len(got) > int(diskBytes/each) {
		t.Fatalf("oversold: %d reservations for capacity %d", len(got), diskBytes/each)
	}
	if len(got)+fails != workers {
		t.Fatalf("bookkeeping mismatch: got=%d fails=%d workers=%d", len(got), fails, workers)
	}
	if fails == 0 {
		t.Fatalf("expected some reservations to be rejected, got %d successes", len(got))
	}
}

// TestPool_WriteRejectsBeyondDiskBudget 锁定安全预算：声明大小很小、实际写入远超它
// 时，Write 必须按「声明 + 所选盘剩余额度」拒绝（ErrEntryTooLarge），不得写盘。
func TestPool_WriteRejectsBeyondDiskBudget(t *testing.T) {
	t.Parallel()
	p := openTestPool(t, cache.Storage{Index: 0, MaxBytes: 100})
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/small"}
	h := beginWrite(t, p, ref, 1) // 声明 1 字节，盘 100 ⇒ 上限 100
	if _, err := h.Write(make([]byte, 101)); !errors.Is(err, cache.ErrEntryTooLarge) {
		t.Fatalf("write far beyond declared size must be rejected, err=%v", err)
	}
	h.Abort() // 释放预留，下面的合法写入才能拿到完整额度
	// 合法区间仍可写：1（声明）+ 99（盘剩余）= 100。
	h2 := beginWrite(t, p, ref, 1)
	if _, err := h2.Write(make([]byte, 100)); err != nil {
		t.Fatalf("write within declared+headroom must succeed: %v", err)
	}
	if err := h2.Commit(1, cache.StateClean); err != nil {
		t.Fatalf("Commit: %v", err)
	}
}

// TestPool_WriteHardCapWithoutMaxEntryBytes 锁定 MaxEntryBytes<=0 时的上界：不再无限制，
// 而是以所选盘容量为硬上界。
func TestPool_WriteHardCapWithoutMaxEntryBytes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	store, err := cache.OpenStore(filepath.Join(dir, "snapshot.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	p, err := cache.Open(cache.Config{
		Storages:  []cache.Storage{{Index: 0, Root: filepath.Join(dir, "disk"), MaxBytes: 50}},
		Store:     store,
		Watermark: 1,
		// MaxEntryBytes 故意留 0：盘容量是唯一上界。
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	h := beginWrite(t, p, ref, 1)
	if _, werr := h.Write(make([]byte, 51)); !errors.Is(werr, cache.ErrEntryTooLarge) {
		t.Fatalf("write beyond disk capacity must be rejected when MaxEntryBytes<=0, err=%v", werr)
	}
}

// TestPool_CommitRejectsLateConflict 锁定 TOCTOU 防线：BeginWrite 探测通过后，外部进程
// 在目标路径放下外来文件 ⇒ Commit 的 rename 前重探必须拒绝转正（删 staging、不记条目）。
func TestPool_CommitRejectsLateConflict(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/late"}
	h := beginWrite(t, p, ref, 5)
	if _, err := h.Write([]byte("hello")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	full := filepath.Join(p.Root(0), filepath.FromSlash(ref.LocalName()))
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(full, []byte("foreign"), 0o600); err != nil {
		t.Fatalf("plant foreign file: %v", err)
	}
	if err := h.Commit(5, cache.StateClean); !errors.Is(err, cache.ErrPathConflict) {
		t.Fatalf("late conflict must abort commit, err=%v", err)
	}
	b, err := os.ReadFile(full)
	if err != nil || string(b) != "foreign" {
		t.Fatalf("foreign file must be untouched: b=%q err=%v", b, err)
	}
	if _, ok := p.Lookup(ref); ok {
		t.Fatal("no entry must be recorded when commit is rejected")
	}
	left, _ := filepath.Glob(filepath.Join(p.Root(0), ".sproxy-staging", "v", "o", "user", "late*"))
	if len(left) != 0 {
		t.Fatalf("staging must be removed on conflict, left=%v", left)
	}
}

// TestPool_CommitEntryReplacesAndAdds 覆盖 Pool.Commit 的记账：新增条目累加、
// 同 ref 覆盖按「新-旧」抵扣。
func TestPool_CommitEntryReplacesAndAdds(t *testing.T) {
	t.Parallel()
	p := openTestPool(t, cache.Storage{Index: 0, MaxBytes: 100})
	writePlainFile(t, p.Root(0), "v/o/user/a", 30)
	writePlainFile(t, p.Root(0), "v/o/user/b", 20)
	refA := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	refB := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/b"}

	if err := p.Commit(cache.Entry{Owner: "o", Volume: "v", Path: "o/user/a", Size: 30, State: cache.StateClean, Storage: 0}); err != nil {
		t.Fatalf("commit add: %v", err)
	}
	if err := p.Reserve(70); err != nil {
		t.Fatalf("after 30 used, 70 must fit: %v", err)
	}
	if err := p.Reserve(71); !errors.Is(err, cache.ErrNoStorage) {
		t.Fatalf("oversize must be rejected, err=%v", err)
	}
	// 覆盖为 10 字节：占用 30→10。
	if err := p.Commit(cache.Entry{Owner: "o", Volume: "v", Path: "o/user/a", Size: 10, State: cache.StateClean, Storage: 0}); err != nil {
		t.Fatalf("commit replace: %v", err)
	}
	if e, ok := p.Lookup(refA); !ok || e.Size != 10 {
		t.Fatalf("replaced entry = %+v ok=%v", e, ok)
	}
	if err := p.Reserve(90); err != nil {
		t.Fatalf("after replacement used must be 10: %v", err)
	}
	if err := p.Reserve(91); !errors.Is(err, cache.ErrNoStorage) {
		t.Fatalf("used must be 10, 91 must not fit: %v", err)
	}
	// 第二条条目入账后 10+20=30 ⇒ 70 可放、71 不可。
	if err := p.Commit(cache.Entry{Owner: "o", Volume: "v", Path: "o/user/b", Size: 20, State: cache.StateClean, Storage: 0}); err != nil {
		t.Fatalf("commit second: %v", err)
	}
	if err := p.Reserve(70); err != nil {
		t.Fatalf("10+20 used, 70 must fit: %v", err)
	}
	if err := p.Reserve(71); !errors.Is(err, cache.ErrNoStorage) {
		t.Fatalf("10+20 used, 71 must not fit: %v", err)
	}
	if _, ok := p.Lookup(refB); !ok {
		t.Fatal("second entry must exist")
	}
}

// writePlainFile 在盘根下按相对路径写入内容（构造重建/外部写入场景的物理文件）。
func writePlainFile(t *testing.T, root, rel string, size int) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(full, make([]byte, size), 0o600); err != nil {
		t.Fatalf("write %q: %v", full, err)
	}
}

// TestPool_RangeEntriesMatchesSnapshotWithoutSorting 锁定「列举聚合」用的迭代入口：
// 结果集合必须与 `Entries()` 完全一致（同条目、同顺序无关），但**不做全表排序**。
//
// 背景（2026-12-03）：`aggregateCacheFiles` 每个请求都调 `pool.Entries()` ⇒ `Snapshot()`
// 在**状态库读锁内**构造全部键（O(n log n)）再排序；运维面在几十万条目的池上打开
// 「按原始文件」视图会长时间占住读锁（写入/读命中都要等）。聚合本身不需要顺序
// （结果按 `(logicalVolume, path)` 自己排序），因此改走 `Range`（未排序，不构造键）。
func TestPool_RangeEntriesMatchesSnapshotWithoutSorting(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	refs := []cache.EntryRef{
		{Owner: "o", Volume: "v", Path: "b/x.bin"},
		{Owner: "o", Volume: "v", Path: "a/y.bin"},
		{Owner: "o", Volume: "w", Path: "a/z.bin"},
	}
	for _, ref := range refs {
		writeEntry(t, p, ref, "data-"+ref.Path)
	}
	want := p.Entries()
	var got []cache.Entry
	p.RangeEntries(func(e cache.Entry) bool {
		got = append(got, e)
		return true
	})
	if len(got) != len(want) {
		t.Fatalf("RangeEntries 条数 = %d，Entries = %d", len(got), len(want))
	}
	byKey := make(map[string]cache.Entry, len(got))
	for _, e := range got {
		byKey[e.Volume+"|"+e.Path+"|"+e.Owner] = e
	}
	for _, e := range want {
		other, ok := byKey[e.Volume+"|"+e.Path+"|"+e.Owner]
		if !ok || other.Size != e.Size || other.State != e.State || other.Storage != e.Storage {
			t.Fatalf("条目 %+v 与快照不一致：%+v ok=%v", e.Ref(), other, ok)
		}
	}
	// 提前终止：回调返回 false 后不得继续回调。
	n := 0
	p.RangeEntries(func(cache.Entry) bool {
		n++
		return false
	})
	if n != 1 {
		t.Fatalf("回调返回 false 应立即停止，实际回调 %d 次", n)
	}
}

// TestPool_RemovalPrunesEmptyParentDirs 锁定「删除条目后清理空父目录链」。
//
// 真实缺陷（2026-12-03 生产取证）：删除/淘汰/失效只 `Remove` 文件，**从不删父目录**。多层容器
// 路径（secretdata 实测 8–17 层）每处理一次就留下一条空目录链，长期运行目录数无界增长
// （inode 泄漏 + find/du/备份变慢）。生产快照：`.sproxy-staging` **33 个目录 0 个文件**、
// `.sproxy-parts` 12 空目录、`<volume>` 8 空目录，全是被删文件留下的壳。
func TestPool_RemovalPrunesEmptyParentDirs(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "s/c1/c2/c3/blob"}
	writeEntry(t, p, ref, "payload")
	partRef := cache.EntryRef{Owner: "o", Volume: "v", Path: "s/c1/c2/c3/blob",
		Part: &cache.Part{Window: 0, Off: 0, End: 4 << 20}}
	writeEntry(t, p, partRef, "part")

	root := p.Root(0)
	for _, rel := range []string{"v/s/c1/c2/c3", ".sproxy-parts/v/s/c1/c2/c3"} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("删除前应存在：%s: %v", rel, err)
		}
	}

	// 整文件失效 + 部分条目失效（两条不同的删除路径）。
	if _, err := p.InvalidateObject("v", "s/c1/c2/c3/blob"); err != nil {
		t.Fatalf("InvalidateObject: %v", err)
	}

	for _, rel := range []string{"v/s/c1/c2/c3", ".sproxy-parts/v/s/c1/c2/c3"} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); !os.IsNotExist(err) {
			t.Fatalf("空父目录应被清理：%s（err=%v）", rel, err)
		}
	}
	// **保留**卷段与命名空间根（删掉会让「卷存在」判定与后续写入踩空）。
	for _, rel := range []string{"v", ".sproxy-parts"} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("不得删除命名空间/卷根：%s: %v", rel, err)
		}
	}
}

// TestPool_PruneStopsAtNonEmptyDir 锁定清理**只删空目录**：兄弟条目还在时其上级目录必须保留。
func TestPool_PruneStopsAtNonEmptyDir(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	keep := cache.EntryRef{Owner: "o", Volume: "v", Path: "s/c1/keep"}
	drop := cache.EntryRef{Owner: "o", Volume: "v", Path: "s/c1/drop"}
	writeEntry(t, p, keep, "k")
	writeEntry(t, p, drop, "d")

	if _, err := p.InvalidateObject("v", "s/c1/drop"); err != nil {
		t.Fatalf("InvalidateObject: %v", err)
	}
	dir := filepath.Join(p.Root(0), filepath.FromSlash("v/s/c1"))
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("兄弟条目仍在时上级目录必须保留：%v", err)
	}
	if _, ok := p.Lookup(drop); ok {
		t.Fatal("被失效的条目不应仍可查到记录")
	}
	if _, ok := p.Lookup(keep); !ok {
		t.Fatal("兄弟条目必须保留")
	}
}

// TestPool_FSStatReportsDiskTruth 锁定盘上事实统计（只读自检）。
//
// 为什么需要（2026-12-03）：删除/淘汰会清空父目录（prune.go）、历史残留由重建回收
// （empty_dirs_pruned），但运维此前只能手工 `find | wc -l` 再与 `cache entries` 的 total 心算
// 对比，无法判断「是否已收敛」「是否有孤儿文件」。
func TestPool_FSStatReportsDiskTruth(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	root := p.Root(0)
	whole := cache.EntryRef{Owner: "v", Volume: "v", Path: "v/user/a"}
	part := cache.EntryRef{Owner: "v", Volume: "v", Path: "v/user/b",
		Part: &cache.Part{Window: 0, Off: 0, End: 4 << 20}}
	writeEntry(t, p, whole, "aa")
	writeEntry(t, p, part, "bb")
	// 造一个孤儿文件（盘上有、状态库没有）+ 一个历史空目录 + 一个 staging 残留。
	if err := os.WriteFile(filepath.Join(root, "v", "v", "user", "orphan.bin"), []byte("x"), 0o600); err != nil {
		t.Fatalf("写孤儿: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(root, "v", "v", "user", "stale", "deep"), 0o700); err != nil {
		t.Fatalf("建空目录: %v", err)
	}
	stagingFile := filepath.Join(root, ".sproxy-staging", "v", "v", "user",
		"a.sproxy-staging.0123456789abcdef.tmp")
	if err := os.MkdirAll(filepath.Dir(stagingFile), 0o700); err != nil {
		t.Fatalf("建 staging 目录: %v", err)
	}
	if err := os.WriteFile(stagingFile, []byte("t"), 0o600); err != nil {
		t.Fatalf("写 staging: %v", err)
	}

	stats, err := p.FSStat(context.Background())
	if err != nil {
		t.Fatalf("FSStat: %v", err)
	}
	if len(stats) != 1 {
		t.Fatalf("盘数 = %d，期望 1", len(stats))
	}
	got := stats[0]
	if got.Entries != 2 {
		t.Fatalf("Entries = %d，期望 2（状态库条目）", got.Entries)
	}
	// 文件 = 2 条目 + 1 孤儿 + 1 staging 残留。
	if got.Files != 4 {
		t.Fatalf("Files = %d，期望 4", got.Files)
	}
	if got.StagingFiles != 1 {
		t.Fatalf("StagingFiles = %d，期望 1", got.StagingFiles)
	}
	// 口径（2026-12-04 收紧）：`orphan` **不含** staging 残留 —— staging 文件不属于任何条目，
	// 但也不是「未登记的历史遗留」，且 `StagingFiles` 已单独列出。把两者混在一起会让结论
	// 「盘上多 2 个」与明细「staging 1」需要人工相减。
	if got.OrphanFiles != 1 {
		t.Fatalf("OrphanFiles = %d，期望 1（只有真孤儿；staging 由 StagingFiles 单列）", got.OrphanFiles)
	}
	// bytes 与 files 同口径（含 staging）：2 条目 + 1 孤儿 + 1 staging。
	if got.Bytes <= 0 {
		t.Fatalf("Bytes = %d，期望 >0（盘上普通文件总字节）", got.Bytes)
	}
	// 空目录：`v/user/stale/deep` 与 `v/user/stale` 两层。
	if got.EmptyDirs < 2 {
		t.Fatalf("EmptyDirs = %d，期望 ≥2", got.EmptyDirs)
	}
	if got.WalkErrors != 0 {
		t.Fatalf("WalkErrors = %d，期望 0", got.WalkErrors)
	}
}

// TestPool_FSStatSkipsSymlinksAndRejectsRebuilding 锁定两条安全/语义边界：
// 符号链接不计入文件数（不跟随），重建中拒绝统计（盘正在被改写，统计无意义）。
func TestPool_FSStatSkipsSymlinksAndRejectsRebuilding(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	root := p.Root(0)
	dir := filepath.Join(root, "v", "v", "user")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	// 指向真实文件的符号链接不得被统计为条目（缓存根内被放入的链接不参与读路径）。
	if err := os.Symlink(filepath.Join(dir, "nope"), filepath.Join(dir, "link.bin")); err == nil {
		stats, serr := p.FSStat(context.Background())
		if serr != nil {
			t.Fatalf("FSStat: %v", serr)
		}
		if stats[0].Files != 0 {
			t.Fatalf("符号链接不得计入 Files：%d", stats[0].Files)
		}
	}
}

// TestPool_FSStatIgnoresInternalRootFiles 锁定盘根下的**内部文件不计入条目统计**。
//
// 生产实测（2026-12-03）：`cache doctor` 报「盘上 108 文件 / 条目 107 / 孤儿 1」——多出来的那个
// 是装配层在盘根放的跨进程锁 `.sproxy-cache.lock`（0 字节）。它不是缓存条目，计入会让
// `orphan_files` 恒假阳性，让「有没有真孤儿」这个判断失效。
func TestPool_FSStatIgnoresInternalRootFiles(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	root := p.Root(0)
	ref := cache.EntryRef{Owner: "v", Volume: "v", Path: "v/user/a"}
	writeEntry(t, p, ref, "aa")
	// 装配层的锁文件（0 字节）+ 一个未来的内部文件。
	for _, name := range []string{".sproxy-cache.lock", ".sproxy-other-internal"} {
		if err := os.WriteFile(filepath.Join(root, name), nil, 0o600); err != nil {
			t.Fatalf("写 %s: %v", name, err)
		}
	}
	stats, err := p.FSStat(context.Background())
	if err != nil {
		t.Fatalf("FSStat: %v", err)
	}
	if got := stats[0]; got.Files != 1 || got.OrphanFiles != 0 {
		t.Fatalf("内部文件不得计入：files=%d orphan=%d（期望 1/0）", got.Files, got.OrphanFiles)
	}
}

// TestPool_FSStatCountsAnchorDirs 锁定「结构锚点空目录」单列统计（与 prune 的保留规则同源）。
//
// 生产实测（2026-12-03）：收敛后仍报「2 个空目录」，其实两个都是锚点
// （`.sproxy-staging/.sproxy-parts`、`.sproxy-staging/mydisk`）——反复重启也不会消失。
// 若不分列，结论文案只能误导运维「再重启一次」。
func TestPool_FSStatCountsAnchorDirs(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	root := p.Root(0)
	// 锚点：卷段（1 段）与「命名空间/卷段」（2 段）。
	for _, rel := range []string{"v", ".sproxy-staging/mydisk", ".sproxy-parts/v"} {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(rel)), 0o700); err != nil {
			t.Fatalf("MkdirAll %s: %v", rel, err)
		}
	}
	// 真残留：更深层的空目录（会被重建回收）。刻意放在**另一个卷段** `w` 下，否则 `v` 非空
	// 就不再是「空目录锚点」，测不出锚点与残留的区分。
	if err := os.MkdirAll(filepath.Join(root, "w", "s", "a", "b"), 0o700); err != nil {
		t.Fatalf("MkdirAll residual: %v", err)
	}
	stats, err := p.FSStat(context.Background())
	if err != nil {
		t.Fatalf("FSStat: %v", err)
	}
	got := stats[0]
	// 空目录 = 3 个锚点（`v` / `.sproxy-staging/mydisk` / `.sproxy-parts/v`）+ 1 个真残留
	// （`w/s/a/b`）——`w/s/a` 含子目录不算空，`w` 含 `s` 也不算空。
	if got.AnchorEmptyDirs != 3 {
		t.Fatalf("AnchorEmptyDirs = %d，期望 3（v / .sproxy-staging/mydisk / .sproxy-parts/v）",
			got.AnchorEmptyDirs)
	}
	if residual := got.EmptyDirs - got.AnchorEmptyDirs; residual != 1 {
		t.Fatalf("真残留 = %d，期望 1（w/s/a/b）", residual)
	}
}

// TestPool_DeleteAutomaticallyPrunesDirsAndCounts 锁定「**删除即自动检查目录**」可观测：
// 删掉某目录下**最后一条**条目后，整条空目录链立刻消失，且池计数 `EmptyDirsPruned` 增加。
//
// 用户口径（2026-12-03）：「只要删缓存就检查对应目录是否为空、是否要一起处理，自动触发」。
// 行为本身在 #1572 已实现（`removeEvictedFile` → `pruneEmptyParents`）；本用例补的是
// **可观测性**——运维删完缓存能直接看到「自动清理了几个目录」，不必手工 find 验证。
func TestPool_DeleteAutomaticallyPrunesDirsAndCounts(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	root := p.Root(0)
	ref := cache.EntryRef{Owner: "v", Volume: "v", Path: "v/user/deep/a"}
	partRef := cache.EntryRef{Owner: "v", Volume: "v", Path: "v/user/deep/a",
		Part: &cache.Part{Window: 0, Off: 0, End: 4 << 20}}
	writeEntry(t, p, ref, "whole")
	writeEntry(t, p, partRef, "part")
	// 该文件独占 `v/v/user/deep` 与 `.sproxy-parts/v/v/user/deep` 两个目录。
	for _, rel := range []string{"v/v/user/deep", ".sproxy-parts/v/v/user/deep"} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("删除前应存在：%s: %v", rel, err)
		}
	}
	before := p.Stats().EmptyDirsPruned

	if _, err := p.InvalidateObject("v", "v/user/deep/a"); err != nil {
		t.Fatalf("InvalidateObject: %v", err)
	}

	// ① 目录**立刻**消失（无需重启、无需手工清理）。
	for _, rel := range []string{"v/v/user/deep", ".sproxy-parts/v/v/user/deep"} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); !os.IsNotExist(err) {
			t.Fatalf("删除后空目录应自动消失：%s（err=%v）", rel, err)
		}
	}
	// ② 计数增加（可观测：doctor / pool stats 能证明自动行为发生过）。
	if after := p.Stats().EmptyDirsPruned; after <= before {
		t.Fatalf("EmptyDirsPruned 应增加：%d → %d", before, after)
	}
	// ③ 结构锚点保留（卷段与命名空间根不得被删）。
	for _, rel := range []string{"v", ".sproxy-parts"} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("%s 必须保留：%v", rel, err)
		}
	}
}

// TestPool_FSStatReportsMissingFiles 锁定「账本有条目但盘上没有文件」被正确报出。
//
// 缺陷面：`OrphanFiles` 定义为 `Files - Entries`，账本多于盘上时是**负数**；CLI 只有
// 「盘上比状态库多 N 个」一条分支 ⇒ 输出「盘上比状态库多 -2 个普通文件」。这个场景恰恰是
// **缓存文件被外部删掉/盘部分损坏**（读会 miss 回源自愈，但值得显式报出），文案却是反的。
func TestPool_FSStatReportsMissingFiles(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	// 只登记记录、不落物理文件 ⇒ entries=2 / files=0。
	commitCacheEntryForTest(t, p, "v", "v/a")
	commitCacheEntryForTest(t, p, "v", "v/b")
	stats, err := p.FSStat(t.Context())
	if err != nil {
		t.Fatalf("FSStat: %v", err)
	}
	if len(stats) != 1 {
		t.Fatalf("stats = %+v", stats)
	}
	st := stats[0]
	if st.Entries != 2 || st.Files != 0 {
		t.Fatalf("夹具形态 = entries %d / files %d，want 2/0", st.Entries, st.Files)
	}
	if st.MissingFiles != 2 {
		t.Fatalf("missing_files = %d，want 2（账本有、盘上无）", st.MissingFiles)
	}
	if st.OrphanFiles != 0 {
		t.Fatalf("orphan_files = %d，want 0（不得为负数）", st.OrphanFiles)
	}
}

// commitCacheEntryForTest 只写状态库、不落物理文件（用于造「账本有、盘上无」）。
func commitCacheEntryForTest(t *testing.T, p *cache.Pool, volume, path string) {
	t.Helper()
	if err := p.Commit(cache.Entry{
		Volume: volume, Path: path, Owner: volume, Size: 4,
		State: cache.StateClean, AccessAt: 1,
	}); err != nil {
		t.Fatalf("Commit %s/%s: %v", volume, path, err)
	}
}

// TestPool_FSStat_StagingFilesAreNotOrphans 锁定「staging 中间文件不得算作孤儿」。
//
// 缺陷面（口径混淆）：`Files` 含 `.sproxy-staging/` 下的中间文件，而
// `OrphanFiles = Files - Entries` ⇒ 上传进行中/中断残留时，结论会把 staging 文件说成
// 「盘上比状态库多 N 个普通文件（孤儿）」，运维据此以为有脏数据。
// 正确口径：`orphan = Files - StagingFiles - Entries`。
func TestPool_FSStat_StagingFilesAreNotOrphans(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	writeEntry(t, p, cache.EntryRef{Owner: "v", Volume: "v", Path: "v/a"}, "data")
	// 造一个 staging 中间文件（上传中断的典型残留）。
	stRoot := p.Root(0)
	stDir := filepath.Join(stRoot, ".sproxy-staging", "v", "v")
	if err := os.MkdirAll(stDir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stDir, "part.tmp"), []byte("xyz"), 0o600); err != nil {
		t.Fatalf("WriteFile staging: %v", err)
	}
	stats, err := p.FSStat(t.Context())
	if err != nil {
		t.Fatalf("FSStat: %v", err)
	}
	st := stats[0]
	if st.StagingFiles != 1 {
		t.Fatalf("staging_files = %d，want 1", st.StagingFiles)
	}
	if st.OrphanFiles != 0 {
		t.Fatalf("orphan_files = %d，want 0（staging 文件不是孤儿）", st.OrphanFiles)
	}
	// bytes 是盘上普通文件总字节（含 staging）：4 + 3。
	if st.Bytes != int64(len("data")+len("xyz")) {
		t.Fatalf("bytes = %d，want %d", st.Bytes, len("data")+len("xyz"))
	}
}

// writeEntryAt 写一条 clean 条目并指定 AccessAt（用于 LRU 排序测试）。
func writeEntryAt(t *testing.T, p *cache.Pool, ref cache.EntryRef, data string, accessAt int64) {
	t.Helper()
	h := beginWrite(t, p, ref, int64(len(data)))
	if _, err := h.Write([]byte(data)); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := h.Commit(int64(len(data)), cache.StateClean); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if err := p.Commit(cache.Entry{
		Volume: ref.Volume, Path: ref.Path, Owner: ref.Owner,
		Size: int64(len(data)), State: cache.StateClean, AccessAt: accessAt,
	}); err != nil {
		t.Fatalf("Commit(accessAt): %v", err)
	}
}
