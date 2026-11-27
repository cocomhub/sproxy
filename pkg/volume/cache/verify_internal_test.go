// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestVerify_AutoBudgetFormula 锁定「budget<=0 = 按条目数自动」的换算（设计 §5.1
// 「N/86400 上限 8/s」）：以 24h 为每日一轮的基准，按 interval 分摊，并按 8 请求/秒封顶。
func TestVerify_AutoBudgetFormula(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		n        int
		interval time.Duration
		want     int
	}{
		{"无条目", 0, 24 * time.Hour, 0},
		{"24h 周期覆盖全部条目", 10, 24 * time.Hour, 10},
		{"1h 周期按比例分摊", 240, time.Hour, 10},
		{"小池每轮至少 1 条", 1, time.Hour, 1},
		{"受 8/s 封顶", 10_000_000, time.Second, 8},
		{"周期小于 1s 仍至少 1 条", 2, time.Millisecond, 1},
		{"预算不超过条目数", 3, 7 * 24 * time.Hour, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := autoVerifyBudget(tc.n, tc.interval); got != tc.want {
				t.Fatalf("autoVerifyBudget(%d, %v) = %d，期望 %d", tc.n, tc.interval, got, tc.want)
			}
		})
	}
}

// TestVerify_EntryBytesMatch 锁定大小判据的纯函数：完整条目按整体大小，部分条目按
// 「远端大小截断到窗口后的应有字节数」（末窗口随远端文件尾截断）。
func TestVerify_EntryBytesMatch(t *testing.T) {
	t.Parallel()
	whole := Entry{Size: 100}
	part := Entry{Size: 1024, Part: &Part{Window: 1, Off: 1024, End: 2048}}
	tail := Entry{Size: 512, Part: &Part{Window: 3, Off: 3072, End: 4096}}
	for _, tc := range []struct {
		name   string
		e      Entry
		remote int64
		want   bool
	}{
		{"完整条目一致", whole, 100, true},
		{"完整条目远端更长", whole, 101, false},
		{"部分条目非末窗口", part, 4096, true},
		{"部分条目远端短于窗口起点", part, 1024, false},
		{"部分条目末窗口随远端截断", tail, 3584, true},
		{"部分条目末窗口远端不足", tail, 3200, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := entryBytesMatch(tc.e, tc.remote); got != tc.want {
				t.Fatalf("entryBytesMatch(%+v, %d) = %v，期望 %v", tc.e, tc.remote, got, tc.want)
			}
		})
	}
}

// TestVerify_StopsAfterConsecutiveFailures 锁定失败退避：远端整体不可用时不得把整轮
// 预算打光（只会加剧拥塞），连续 Stat 错误达到阈值即结束本轮。
func TestVerify_StopsAfterConsecutiveFailures(t *testing.T) {
	t.Parallel()
	p, _, _, _ := newInternalRebuildPool(t, "v")
	for i, rel := range []string{"o/user/a", "o/user/b", "o/user/c", "o/user/d", "o/user/e"} {
		writeInternalClean(t, p, EntryRef{Owner: "o", Volume: "v", Path: rel}, string(rune('a'+i)))
	}
	calls := 0
	stat := func(context.Context, string) (int64, int64, error) {
		calls++
		return 0, 0, errors.New("远端不可达")
	}
	stats, err := p.VerifyOnce(context.Background(), 10, stat)
	if err != nil {
		t.Fatalf("VerifyOnce: %v", err)
	}
	if calls != verifyFailureBackoff {
		t.Fatalf("连续失败阈值下远端调用次数 = %d，期望 %d", calls, verifyFailureBackoff)
	}
	if stats.Failed != verifyFailureBackoff || stats.Checked != verifyFailureBackoff {
		t.Fatalf("stats = %+v，期望 failed=checked=%d", stats, verifyFailureBackoff)
	}
	if n := p.store.Len(); n != 5 {
		t.Fatalf("失败退避不得改动条目，剩余 %d 条", n)
	}
}

// TestVerify_SkipsDuringRebuild 锁定与启动重建的并发语义：重建期间整轮跳过（不调远端、
// 不改状态），结束后恢复。
func TestVerify_SkipsDuringRebuild(t *testing.T) {
	t.Parallel()
	p, store, _, _ := newInternalRebuildPool(t, "v")
	ref := EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	writeInternalClean(t, p, ref, "data")

	started := make(chan struct{})
	release := make(chan struct{})
	p.rebuildHook = func() {
		close(started)
		<-release
	}
	done := make(chan error, 1)
	go func() { done <- p.Rebuild() }()
	<-started

	calls := 0
	stat := func(context.Context, string) (int64, int64, error) {
		calls++
		return 0, 0, nil
	}
	stats, err := p.VerifyOnce(context.Background(), 10, stat)
	if err != nil {
		t.Fatalf("重建期间 VerifyOnce 应跳过而非报错: %v", err)
	}
	if calls != 0 || stats.Checked != 0 {
		t.Fatalf("重建期间不得核对：calls=%d stats=%+v", calls, stats)
	}
	if _, ok := store.Get(ref); !ok {
		t.Fatal("重建期间条目必须保留")
	}

	close(release)
	if rerr := <-done; rerr != nil {
		t.Fatalf("Rebuild: %v", rerr)
	}
}

// TestVerify_DetachRecheckAfterClose 锁定摘除阶段的锁内复核（M-3）：候选快照之后池被关闭时，
// 摘除入口必须再次检查 closed/rebuilding，不得改动状态库与物理文件。
func TestVerify_DetachRecheckAfterClose(t *testing.T) {
	t.Parallel()
	p, store, _, root := newInternalRebuildPool(t, "v")
	ref := EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	writeInternalClean(t, p, ref, "data")
	if cerr := p.Close(); cerr != nil {
		t.Fatalf("Close: %v", cerr)
	}
	key := affinityKey{owner: "o", volume: "v", path: ref.Path}
	p.mu.Lock()
	doomed, preserved, done := p.detachVerifyGroupLocked(key, false)
	p.mu.Unlock()
	if done || len(doomed) != 0 || preserved != 0 {
		t.Fatalf("关闭后不得摘除：done=%v doomed=%d preserved=%d", done, len(doomed), preserved)
	}
	if _, ok := store.Get(ref); !ok {
		t.Fatal("关闭后记录必须保留")
	}
	if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(ref.LocalName()))); err != nil {
		t.Fatalf("关闭后物理文件必须保留: %v", err)
	}
}

// TestVerify_DetachRecheckDuringRebuild 锁定同一复核对 rebuilding 生效（与 evict 同语义）。
func TestVerify_DetachRecheckDuringRebuild(t *testing.T) {
	t.Parallel()
	p, store, _, _ := newInternalRebuildPool(t, "v")
	ref := EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	writeInternalClean(t, p, ref, "data")
	p.rebuilding.Store(true)
	key := affinityKey{owner: "o", volume: "v", path: ref.Path}
	p.mu.Lock()
	doomed, preserved, done := p.detachVerifyGroupLocked(key, false)
	p.mu.Unlock()
	p.rebuilding.Store(false)
	if done || len(doomed) != 0 || preserved != 0 {
		t.Fatalf("重建期间不得摘除：done=%v doomed=%d preserved=%d", done, len(doomed), preserved)
	}
	if _, ok := store.Get(ref); !ok {
		t.Fatal("重建期间记录必须保留")
	}
}
