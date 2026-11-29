// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

// evict_toctou_internal_test.go 锁定「锁外收集 → 锁内摘除」重构引入的三项 TOCTOU 守卫
// （安全审查 MEDIUM-1/2/3）。注入点都是实例字段（evictWindowHook），并行用例互不影响。

import (
	"context"
	"path/filepath"
	"testing"
)

// newTwoDiskPool 构造两盘缓存池（MaxBytes 各 1 MiB，关闭后台 flusher）。
func newTwoDiskPool(t *testing.T) *Pool {
	t.Helper()
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	p, err := Open(Config{
		Storages: []Storage{
			{Index: 0, Root: filepath.Join(dir, "disk0"), MaxBytes: 1 << 20},
			{Index: 1, Root: filepath.Join(dir, "disk1"), MaxBytes: 1 << 20},
		},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: 1 << 20,
		Volumes:       []string{"v"},
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	p.StopFlusher()
	t.Cleanup(func() { _ = p.Close() })
	return p
}

// commitAt 直接向状态库登记一条 clean 条目并记账（不落物理文件：本用例只关心元数据守卫）。
func commitAt(t *testing.T, p *Pool, owner, path string, storage int) EntryRef {
	t.Helper()
	e := Entry{Owner: owner, Volume: "v", Path: path, Size: 4,
		State: StateClean, Storage: storage, AccessAt: 1}
	if err := p.Commit(e); err != nil {
		t.Fatalf("Commit(%s/%s): %v", owner, path, err)
	}
	return e.Ref()
}

// TestEvict_RejectsGroupThatGrewOntoAnotherDisk 锁定 MEDIUM-1：单盘淘汰（fromStorage=idx）
// 在锁外收集之后，组被并发加入**另一块盘**的成员 ⇒ 锁内重验必须拒绝该组（不得误删超范围
// 条目）。
func TestEvict_RejectsGroupThatGrewOntoAnotherDisk(t *testing.T) {
	t.Parallel()
	p := newTwoDiskPool(t)
	ref := commitAt(t, p, "o", "o/user/a", 0)

	// 窗口内：同一文件在盘 1 新增一个窗口部分条目（组变成跨盘）。
	p.evictWindowHook = func() {
		part := &Part{Window: 0, Off: 0, End: 4}
		if err := p.Commit(Entry{Owner: "o", Volume: "v", Path: "o/user/a", Part: part,
			Size: 4, State: StateClean, Storage: 1, AccessAt: 1}); err != nil {
			t.Errorf("Commit(cross-disk part): %v", err)
		}
	}
	res, err := p.evictTo(0, 0)
	if err != nil {
		t.Fatalf("evictTo: %v", err)
	}
	if res.Entries != 0 {
		t.Fatalf("跨盘组不得参与单盘淘汰：%+v", res)
	}
	if _, ok := p.store.Get(ref); !ok {
		t.Fatal("原条目必须保留（组已跨盘 ⇒ 本次跳过）")
	}
}

// TestEvict_AbortsWhenRebuildCompletedInsideWindow 锁定 MEDIUM-2：锁外收集期间完成了
// 一次重建（rebuilding 已复位）⇒ 本批候选作废（重建可能已整体改写状态库）。
func TestEvict_AbortsWhenRebuildCompletedInsideWindow(t *testing.T) {
	t.Parallel()
	p := newTwoDiskPool(t)
	ref := commitAt(t, p, "o", "o/user/a", 0)

	p.evictWindowHook = func() {
		// 模拟「窗口内重建开始并结束」：递增代际但复位 rebuilding（hook 后立即返回）。
		p.rebuildEpoch.Add(1)
	}
	res, err := p.evictTo(0, 0)
	if err != nil {
		t.Fatalf("evictTo: %v", err)
	}
	if res.Entries != 0 {
		t.Fatalf("重建代际变化的候选必须作废：%+v", res)
	}
	if _, ok := p.store.Get(ref); !ok {
		t.Fatal("作废批次不得删除任何条目")
	}
}

// TestEvict_AbortsWhenRebuildInProgressInsideWindow 锁定 MEDIUM-2：锁外收集期间重建
// 正在进行（rebuilding=true）⇒ 同样放弃本批。
func TestEvict_AbortsWhenRebuildInProgressInsideWindow(t *testing.T) {
	t.Parallel()
	p := newTwoDiskPool(t)
	ref := commitAt(t, p, "o", "o/user/a", 0)

	p.evictWindowHook = func() { p.rebuilding.Store(true) }
	defer p.rebuilding.Store(false)
	res, err := p.evictTo(0, 0)
	if err != nil {
		t.Fatalf("evictTo: %v", err)
	}
	if res.Entries != 0 {
		t.Fatalf("重建中的候选必须作废：%+v", res)
	}
	if _, ok := p.store.Get(ref); !ok {
		t.Fatal("作废批次不得删除任何条目")
	}
}

// TestEvict_ReportsClosedIfClosedInsideWindow 锁定 MEDIUM-2：锁外收集期间池被关闭 ⇒
// 返回 ErrPoolClosed（与入口语义一致）。
func TestEvict_ReportsClosedIfClosedInsideWindow(t *testing.T) {
	t.Parallel()
	p := newTwoDiskPool(t)
	commitAt(t, p, "o", "o/user/a", 0)

	p.evictWindowHook = func() {
		p.mu.Lock()
		p.closed = true
		p.mu.Unlock()
	}
	if _, err := p.evictTo(0, 0); err == nil {
		t.Fatal("窗口内关闭池必须返回 ErrPoolClosed")
	}
	// 手工复位并真正关闭：t.Cleanup 里的 Close 会因 closed 提前返回，句柄不会被释放。
	p.mu.Lock()
	p.closed = false
	p.mu.Unlock()
	if cerr := p.Close(); cerr != nil {
		t.Fatalf("Close: %v", cerr)
	}
}

// TestVerify_DoesNotDeleteNewMemberAddedDuringStat 锁定 MEDIUM-3 与 C-1.5：远端 Stat（锁外）
// 期间组被改写时，绝不能用采样前的旧快照授权删除。
//
// 现行契约为「整组本轮跳过」（采样指纹不符，见 groupFingerprint）：既**不删**（MEDIUM-3 的
// 原始诉求），也不按陈旧采样升 clean（升 clean 必须以当前组与远端事实同时可比为前提）。
// 下一轮以新形态重新采样即收敛——用例随后验证收敛确实发生。
func TestVerify_DoesNotDeleteNewMemberAddedDuringStat(t *testing.T) {
	t.Parallel()
	p := newTwoDiskPool(t)
	ref := commitAt(t, p, "o", "o/user/a", 0)
	seed, ok := p.store.Get(ref)
	if !ok {
		t.Fatal("前置：条目必须存在")
	}
	seed.State = StateUnverified // 核对路径针对 unverified → clean
	if perr := p.store.Put(seed); perr != nil {
		t.Fatalf("Put(unverified): %v", perr)
	}

	// 远端大小是 5；候选快照里条目大小是 4（看起来陈旧）。stat 期间并发把该条目**改写为
	// 与远端一致（size=5）**。若删除授权基于请求前的旧快照，就会把这份已经一致的记录删掉；
	// 基于采样指纹则整组跳过（本轮不动），下一轮再按新形态判定。
	stat := func(_ context.Context, got EntryRef) (int64, int64, error) {
		cur, ok := p.store.Get(got)
		if !ok {
			t.Fatalf("前置：条目必须存在")
		}
		cur.Size = 5
		if perr := p.store.Put(cur); perr != nil {
			t.Errorf("Put(rewritten): %v", perr)
		}
		return 5, 0, nil
	}
	stats, err := p.VerifyOnce(context.Background(), 0, stat)
	if err != nil {
		t.Fatalf("VerifyOnce: %v", err)
	}
	if stats.Removed != 0 || stats.Promoted != 0 {
		t.Fatalf("采样后组被改写 ⇒ 本轮不得改动（既不删也不升）：%+v", stats)
	}
	if _, ok := p.store.Get(ref); !ok {
		t.Fatal("与远端一致的记录不得被删除")
	}

	// 下一轮：形态已稳定（size=5 与远端一致）⇒ 正常升 clean，证明跳过不是永久停滞。
	again := func(context.Context, EntryRef) (int64, int64, error) { return 5, 0, nil }
	stats, err = p.VerifyOnce(context.Background(), 0, again)
	if err != nil {
		t.Fatalf("第二轮 VerifyOnce: %v", err)
	}
	if stats.Promoted != 1 || stats.Removed != 0 {
		t.Fatalf("稳定后应按锁内当前组升 clean：%+v", stats)
	}
	if got, ok := p.store.Get(ref); !ok || got.State != StateClean {
		t.Fatalf("条目应升 clean：%+v ok=%v", got, ok)
	}
}
