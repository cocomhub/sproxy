// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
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
	foreignDir := filepath.Join(p.Root(0), "o", "user")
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

func TestPool_CommitLocalOnlyState(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	h := beginWrite(t, p, ref, 5)
	if _, err := h.Write([]byte("hello")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	// 空状态串按默认 clean 处理；显式 local_only 必须被保留。
	if err := h.Commit(5, cache.StateLocalOnly); err != nil {
		t.Fatalf("Commit local_only: %v", err)
	}
	e, ok := p.Lookup(ref)
	if !ok || e.State != cache.StateLocalOnly {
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

func TestPool_LookupKeepsLocalOnlyRecordWhenFileMissing(t *testing.T) {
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
	if cerr := h.Commit(5, cache.StateLocalOnly); cerr != nil {
		t.Fatalf("Commit local_only: %v", cerr)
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
	// local_only 尚未上传远端：物理文件丢失也不得删除记录（补传依据）。
	if rec, ok := reopened.Get(ref); !ok || rec.State != cache.StateLocalOnly {
		t.Fatalf("local_only record must survive file loss: %+v ok=%v", rec, ok)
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
