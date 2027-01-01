// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package capacity

// ledger_store_and_phys_gaps_test.go 补齐容量账本存储层与物理口径的剩余低覆盖分支：
//   - `ledgerStore` 接口的三种实现方法全集（此前 `osStore.truncate/deleteFile`、`memStore.list/
//     truncate/deleteFile/readFileRetry`、`fsStore.list/truncate/deleteFile/close` 全 0%）；
//   - `readFileWithRetry`（成功首试 / 瞬时错误重试后成功 / 全部失败）；
//   - 进程级计数访问器（`LedgerDegradedCount` 等）与 `LedgerCounter.Flush`；
//   - `physSizeChecked` 三分支（物理能力命中 / 物理缺失回落逻辑 / Stat 失败不可判定）；
//   - `newVolumeLedgerCounter` 卷 FS 不可用 ⇒ 内存降级（仍强制上限）；`newVolumeLedgerCounterLocal`
//     节点本地目录不可用 ⇒ fail-closed（**不得**降级内存，否则重启后限额放宽）。

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestLedgerStore_OSStoreContract：osStore 的 list/truncate/deleteFile/readFileRetry/close。
func TestLedgerStore_OSStoreContract(t *testing.T) {
	t.Parallel()
	st, err := newOSStore(t.TempDir())
	if err != nil {
		t.Fatalf("newOSStore: %v", err)
	}
	if err := st.writeAtomic("a.txt", []byte("hello")); err != nil {
		t.Fatalf("writeAtomic: %v", err)
	}
	if b, ok, rerr := st.readFileRetry("a.txt"); rerr != nil || !ok || string(b) != "hello" {
		t.Fatalf("readFileRetry=%q ok=%v err=%v", b, ok, rerr)
	}
	names, lerr := st.list()
	if lerr != nil || len(names) == 0 {
		t.Fatalf("list=%v err=%v", names, lerr)
	}
	found := false
	for _, n := range names {
		if n == "a.txt" {
			found = true
		}
	}
	if !found {
		t.Fatalf("list 应含 a.txt: %v", names)
	}
	if aerr := st.appendLine("b.log", "1\n"); aerr != nil {
		t.Fatalf("appendLine: %v", aerr)
	}
	if terr := st.truncate("b.log"); terr != nil {
		t.Fatalf("truncate: %v", terr)
	}
	if b, ok, rerr := st.readFile("b.log"); rerr != nil || !ok || len(b) != 0 {
		t.Fatalf("truncate 后应为空文件: %q ok=%v err=%v", b, ok, rerr)
	}
	if derr := st.deleteFile("a.txt"); derr != nil {
		t.Fatalf("deleteFile: %v", derr)
	}
	if _, ok, _ := st.readFile("a.txt"); ok {
		t.Fatal("deleteFile 后文件应不存在")
	}
	// 删除不存在文件幂等（os.IsNotExist 不报错）。
	if derr := st.deleteFile("a.txt"); derr != nil {
		t.Fatalf("重复 deleteFile 应幂等: %v", derr)
	}
	if err := st.close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

// TestLedgerStore_MemStoreContract：memStore 的 list/truncate/deleteFile/readFileRetry/close。
func TestLedgerStore_MemStoreContract(t *testing.T) {
	t.Parallel()
	ms := newMemStore()
	if _, ok, err := ms.readFileRetry("missing"); err != nil || ok {
		t.Fatalf("缺失应为 (false,nil): ok=%v err=%v", ok, err)
	}
	if err := ms.appendLine("x.log", "5\n"); err != nil {
		t.Fatalf("appendLine: %v", err)
	}
	names, err := ms.list()
	if err != nil || len(names) != 1 || names[0] != "x.log" {
		t.Fatalf("list=%v err=%v", names, err)
	}
	if err := ms.truncate("x.log"); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	if _, ok, _ := ms.readFile("x.log"); ok {
		t.Fatal("truncate 后应删除条目")
	}
	if err := ms.deleteFile("nope"); err != nil {
		t.Fatalf("deleteFile 缺失应幂等: %v", err)
	}
	if err := ms.writeAtomic("y", []byte("1")); err != nil {
		t.Fatalf("writeAtomic: %v", err)
	}
	if err := ms.deleteFile("y"); err != nil {
		t.Fatalf("deleteFile: %v", err)
	}
	if _, ok, _ := ms.readFile("y"); ok {
		t.Fatal("deleteFile 后条目应消失")
	}
	if err := ms.close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

// TestLedgerStore_FSStoreContract：fsStore 的 list（正常/不可列 ⇒ 空）/truncate/deleteFile/close，
// 以及降级到内存后各方法委托到 mem。
func TestLedgerStore_FSStoreContract(t *testing.T) {
	t.Parallel()
	fs := syncpkg.NewLocalFS(t.TempDir(), slog.New(slog.DiscardHandler))
	st, err := newFSStore(fs, "meta/quota")
	if err != nil {
		t.Fatalf("newFSStore: %v", err)
	}
	// 空目录 → list 返回空；不可列目录 → (nil,nil)（视作尚无账本，不降级）。
	if names, lerr := st.list(); lerr != nil || len(names) != 0 {
		t.Fatalf("空目录 list=%v err=%v", names, lerr)
	}
	bad := &fsStore{fs: fs, dir: "no-such-dir"}
	if names, lerr := bad.list(); lerr != nil || names != nil {
		t.Fatalf("不可列目录应返回 (nil,nil)，got %v/%v", names, lerr)
	}

	if werr := st.writeAtomic("a.log", []byte("1\n")); werr != nil {
		t.Fatalf("writeAtomic: %v", werr)
	}
	if names, lerr := st.list(); lerr != nil || len(names) != 1 || names[0] != "a.log" {
		t.Fatalf("list=%v err=%v", names, lerr)
	}
	if b, ok, rerr := st.readFileRetry("a.log"); rerr != nil || !ok || string(b) != "1\n" {
		t.Fatalf("readFileRetry=%q ok=%v err=%v", b, ok, rerr)
	}
	if terr := st.truncate("a.log"); terr != nil {
		t.Fatalf("truncate: %v", terr)
	}
	if b, ok, rerr := st.readFile("a.log"); rerr != nil || !ok || len(b) != 0 {
		t.Fatalf("truncate 后应为空: %q ok=%v err=%v", b, ok, rerr)
	}
	if derr := st.deleteFile("a.log"); derr != nil {
		t.Fatalf("deleteFile: %v", derr)
	}
	if _, ok, _ := st.readFile("a.log"); ok {
		t.Fatal("deleteFile 后应不存在")
	}
	if err := st.close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	// 降级后（mem 生效）各方法委托内存实现，不再触达卷 FS。
	st.mem = newMemStore()
	if err := st.writeAtomic("m.log", []byte("2")); err != nil {
		t.Fatalf("降级 writeAtomic: %v", err)
	}
	if names, lerr := st.list(); lerr != nil || len(names) != 1 || names[0] != "m.log" {
		t.Fatalf("降级 list=%v err=%v", names, lerr)
	}
	if err := st.truncate("m.log"); err != nil {
		t.Fatalf("降级 truncate: %v", err)
	}
	if _, ok, _ := st.readFile("m.log"); ok {
		t.Fatal("降级 truncate 后应删除")
	}
	if err := st.deleteFile("m.log"); err != nil {
		t.Fatalf("降级 deleteFile: %v", err)
	}
}

// TestReadFileWithRetry：首试成功不发延迟；瞬时错误重试后成功；持续错误返回最后一次错误。
func TestReadFileWithRetry(t *testing.T) {
	t.Parallel()
	// 首试成功。
	calls := 0
	b, ok, err := readFileWithRetry(func() ([]byte, bool, error) {
		calls++
		return []byte("v"), true, nil
	})
	if err != nil || !ok || string(b) != "v" || calls != 1 {
		t.Fatalf("首试成功不符: %q/%v/%v calls=%d", b, ok, err, calls)
	}

	// 第二次成功（一次 200ms 重试延迟）。
	calls = 0
	b, ok, err = readFileWithRetry(func() ([]byte, bool, error) {
		calls++
		if calls == 1 {
			return nil, false, errors.New("transient")
		}
		return []byte("ok"), true, nil
	})
	if err != nil || !ok || string(b) != "ok" || calls != 2 {
		t.Fatalf("重试后成功不符: %q/%v/%v calls=%d", b, ok, err, calls)
	}

	// 持续失败：重试次数用尽后返回最后一次错误与最后一次结果。
	calls = 0
	lastErr := errors.New("persistent")
	_, ok, err = readFileWithRetry(func() ([]byte, bool, error) {
		calls++
		return []byte("stale"), false, lastErr
	})
	if !errors.Is(err, lastErr) || ok || calls != ledgerReadRetries {
		t.Fatalf("持续失败应重试 %d 次并返回最后错误: calls=%d ok=%v err=%v", ledgerReadRetries, calls, ok, err)
	}
}

// TestLedgerCountersAndFlush：进程级计数访问器返回非负值；LedgerCounter.Flush 为 no-op。
func TestLedgerCountersAndFlush(t *testing.T) {
	t.Parallel()
	if CorruptLedgerCount() < 0 || LedgerDegradedCount() < 0 || LedgerMemFallbackCount() < 0 || LedgerBaselineFailCount() < 0 {
		t.Fatal("计数访问器不应返回负值")
	}
	var nilC *LedgerCounter
	if err := nilC.Flush(); err != nil {
		t.Fatalf("nil Flush 应 nil，got %v", err)
	}
	if err := (&LedgerCounter{}).Flush(); err != nil {
		t.Fatalf("Flush 应 nil，got %v", err)
	}
}

// physStubFS 是带物理足迹能力的 FS 替身（可注入 Stat 错误）。
type physStubFS struct {
	syncpkg.FS
	foot   map[string]int64
	statEr error
}

func (p *physStubFS) PhysFootprint(rel string) (int64, bool) {
	n, ok := p.foot[rel]
	return n, ok
}
func (p *physStubFS) PhysBound(logical int64) int64 { return logical * 3 }
func (p *physStubFS) Stat(ctx context.Context, rel string) (*syncpkg.Entry, error) {
	if p.statEr != nil {
		return nil, p.statEr
	}
	return p.FS.Stat(ctx, rel)
}

// TestPhysSizeChecked_Branches：物理命中 / 物理缺失回落逻辑（含不存在与 Stat 失败）/ 无能力。
func TestPhysSizeChecked_Branches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := syncpkg.NewLocalFS(t.TempDir(), slog.New(slog.DiscardHandler))
	if err := base.WriteFile(ctx, syncpkg.LogicalKey{}, "f.bin", strings.NewReader("123456"), 6, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	// 有物理能力：命中 ⇒ 直接返回物理值（不查逻辑）。
	stub := &physStubFS{FS: base, foot: map[string]int64{"f.bin": 99}}
	f := &CapacityFS{inner: stub}
	if n, ok := f.physSizeChecked(ctx, "f.bin"); !ok || n != 99 {
		t.Fatalf("物理命中应返回 (%d,true)，got (%d,%v)", 99, n, ok)
	}
	// 物理能力存在但该 rel 无物理记录 ⇒ 回落 inner Stat 逻辑值。
	stub.foot = map[string]int64{}
	if n, ok := f.physSizeChecked(ctx, "f.bin"); !ok || n != 6 {
		t.Fatalf("物理缺失应回落逻辑值 (6,true)，got (%d,%v)", n, ok)
	}
	// 回落 Stat：不存在 ⇒ (0,true)（确定不存在）。
	if n, ok := f.physSizeChecked(ctx, "missing.bin"); !ok || n != 0 {
		t.Fatalf("不存在应 (0,true)，got (%d,%v)", n, ok)
	}
	// 回落 Stat 失败 ⇒ (0,false)（不可判定，调用方不得当 0）。
	stub.statEr = errors.New("io timeout")
	if n, ok := f.physSizeChecked(ctx, "f.bin"); ok || n != 0 {
		t.Fatalf("Stat 失败应 (0,false)，got (%d,%v)", n, ok)
	}

	// 无物理能力：走 innerSizeChecked（成功 / 不存在 / 错误）。
	stub.statEr = nil
	plain := &CapacityFS{inner: stub}
	stub.foot = nil
	if n, ok := plain.physSizeChecked(ctx, "f.bin"); !ok || n != 6 {
		t.Fatalf("无物理能力应返回逻辑值 (6,true)，got (%d,%v)", n, ok)
	}
}

// TestNewVolumeLedgerCounter_FallbackAndFailClosed：
// 卷 FS 不可用 ⇒ 退回内存账本（上限仍强制）；节点本地目录不可用 ⇒ fail-closed 拒写（不降级）。
func TestNewVolumeLedgerCounter_FallbackAndFailClosed(t *testing.T) {
	t.Parallel()

	// 卷 FS 为 nil（承载不了账本）⇒ 退回内存账本；上限仍强制。
	c := newVolumeLedgerCounter(nil, 10, nil, 0)
	if c == nil {
		t.Fatal("应返回可用计数器（内存降级）")
	}
	if c.Degraded() {
		t.Fatal("内存降级账本本身仍可用（Degraded=false）")
	}
	if err := c.TryAdd(6); err != nil {
		t.Fatalf("TryAdd 6: %v", err)
	}
	if err := c.TryAdd(5); err == nil {
		t.Fatal("内存账本仍必须强制上限（10 已用 6，再加 5 应拒）")
	}

	// 节点本地目录不可用（路径是普通文件）⇒ fail-closed：initErr ⇒ Degraded 且拒写（**不得**降级内存）。
	tmp := t.TempDir()
	blocker := filepath.Join(tmp, "blocked")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatalf("写占位文件: %v", err)
	}
	local := newVolumeLedgerCounterLocal(blocker, 100, nil, 0)
	if !local.Degraded() {
		t.Fatal("节点本地账本打开失败必须 fail-closed（Degraded=true）")
	}
	if err := local.TryAdd(1); err == nil {
		t.Fatal("fail-closed 账本必须拒写")
	}
}

// TestLedgerCounter_LifecycleBaselineAndCompact：基线注入幂等、释放钳制到 0、Compact/Reap 与 nil 安全。
func TestLedgerCounter_LifecycleBaselineAndCompact(t *testing.T) {
	t.Parallel()

	// 节点本地账本：基线注入一次，重复装配不翻倍；Add/Release/Compact/Reap。
	dir := t.TempDir()
	c := newVolumeLedgerCounterLocal(dir, 100, nil, 3)
	if c.Degraded() || c.Used() != 3 {
		t.Fatalf("基线注入后应 Used=3 且可用: degraded=%v used=%d", c.Degraded(), c.Used())
	}
	if err := c.TryAdd(2); err != nil {
		t.Fatalf("TryAdd(2): %v", err)
	}
	if c.Used() != 5 {
		t.Fatalf("Used=%d want 5", c.Used())
	}
	// 再次装配同一目录（baselineUsed 仍为 3）：账本非空 ⇒ 不再注入（幂等）。
	c2 := newVolumeLedgerCounterLocal(dir, 100, nil, 3)
	if c2.Used() != 5 {
		t.Fatalf("重复基线注入导致翻倍: Used=%d want 5", c2.Used())
	}
	// Compact 后 Used 不变（分片折入基线）。
	if err := c2.Compact(); err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if c2.Used() != 5 {
		t.Fatalf("Compact 后 Used=%d want 5", c2.Used())
	}
	if err := c2.ReapEmptyShards(); err != nil {
		t.Fatalf("ReapEmptyShards: %v", err)
	}
	// Release 超过已用 ⇒ 钳制到 0（不得拖负，防 fail-open）。
	c2.Release(1000)
	if c2.Used() != 0 {
		t.Fatalf("Release 超量应钳制到 0，got %d", c2.Used())
	}
	if c2.Capacity() != 100 {
		t.Fatalf("Capacity=%d want 100", c2.Capacity())
	}

	// 卷内 FS 账本（LocalFS）：基线注入一次并幂等。
	fs := syncpkg.NewLocalFS(t.TempDir(), slog.New(slog.DiscardHandler))
	vc := newVolumeLedgerCounter(fs, 100, nil, 7)
	if vc.Degraded() || vc.Used() != 7 {
		t.Fatalf("卷 FS 账本基线应 Used=7: degraded=%v used=%d", vc.Degraded(), vc.Used())
	}
	vc2 := newVolumeLedgerCounter(fs, 100, nil, 7)
	if vc2.Used() != 7 {
		t.Fatalf("卷 FS 账本重复注入应幂等: Used=%d want 7", vc2.Used())
	}

	// nil / 零值计数器安全。
	var nilC *LedgerCounter
	if nilC.Used() != 0 || nilC.Capacity() != 0 || !nilC.Degraded() {
		t.Fatal("nil 计数器零值语义不符")
	}
	nilC.Release(10)
	if err := nilC.TryAdd(0); err != nil {
		t.Fatalf("TryAdd(0) 应 nil: %v", err)
	}
	if err := nilC.TryAdd(1); !errors.Is(err, ErrLedgerDegraded) {
		t.Fatalf("nil TryAdd(1) 应 ErrLedgerDegraded，got %v", err)
	}
	if err := nilC.Compact(); err != nil {
		t.Fatalf("nil Compact 应 nil，got %v", err)
	}
	if err := nilC.ReapEmptyShards(); err != nil {
		t.Fatalf("nil ReapEmptyShards 应 nil，got %v", err)
	}
	if (&LedgerCounter{}).Used() != 0 {
		t.Fatal("零值计数器 Used 应为 0")
	}
}
