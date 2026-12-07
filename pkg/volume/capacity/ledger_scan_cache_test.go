// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package capacity

import (
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// countStatStore 记录读次数与 stat 次数（包装真实 osStore ⇒ 行为一致）。
type countStatStore struct {
	*osStore
	reads atomic.Int64
	stats atomic.Int64
}

func (c *countStatStore) readFile(name string) ([]byte, bool, error) {
	if strings.Contains(name, "shard.") {
		c.reads.Add(1)
	}
	return c.osStore.readFile(name)
}

func (c *countStatStore) statFile(name string) (int64, time.Time, bool, error) {
	c.stats.Add(1)
	return c.osStore.statFile(name)
}

// TestLedger_ShardSumCacheSkipsUnchangedReads 锁定分片求和缓存：
// 分片未变（size+mtime 相同）⇒ Total() 不重新读内容；追加后必须重新读取并反映新和。
func TestLedger_ShardSumCacheSkipsUnchangedReads(t *testing.T) {
	t.Parallel()
	base, err := newOSStore(filepath.Join(t.TempDir(), "quota"))
	if err != nil {
		t.Fatalf("newOSStore: %v", err)
	}
	cs := &countStatStore{osStore: base}
	l, err := newLedger(cs, "node-cache")
	if err != nil {
		t.Fatalf("newLedger: %v", err)
	}
	defer l.Close()

	if err := l.Add(5); err != nil {
		t.Fatalf("Add(5): %v", err)
	}
	if err := l.Add(7); err != nil {
		t.Fatalf("Add(7): %v", err)
	}
	total1, ok := l.Total()
	if !ok || total1 != 12 {
		t.Fatalf("首次 Total = (%d,%v)，want (12,true)", total1, ok)
	}
	reads1 := cs.reads.Load()

	total2, ok := l.Total()
	if !ok || total2 != 12 {
		t.Fatalf("二次 Total = (%d,%v)，want (12,true)", total2, ok)
	}
	if got := cs.reads.Load(); got != reads1 {
		t.Fatalf("分片未变时不得重新读取内容：reads %d → %d", reads1, got)
	}
	if cs.stats.Load() < 2 {
		t.Fatalf("应至少 stat 2 次（每次 Total 都要校验 size/mtime），got %d", cs.stats.Load())
	}

	if err := l.Add(3); err != nil {
		t.Fatalf("Add(3): %v", err)
	}
	total3, ok := l.Total()
	if !ok || total3 != 15 {
		t.Fatalf("追加后 Total = (%d,%v)，want (15,true)", total3, ok)
	}
	if cs.reads.Load() <= reads1 {
		t.Fatal("分片变化后必须重新读取内容")
	}
}

// TestLedger_ShardSumCacheSeesOtherProcessAppend 锁定跨进程正确性：其他 node 追加后，
// 本实例的 Total() 必须通过 size/mtime 变化重新读取并看到新和（缓存不得冻结视图）。
func TestLedger_ShardSumCacheSeesOtherProcessAppend(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "quota")
	l1, err := OpenLedger(dir, "node-a")
	if err != nil {
		t.Fatalf("OpenLedger(a): %v", err)
	}
	defer l1.Close()
	l2, err := OpenLedger(dir, "node-b")
	if err != nil {
		t.Fatalf("OpenLedger(b): %v", err)
	}
	defer l2.Close()

	if err := l1.Add(10); err != nil {
		t.Fatalf("l1.Add: %v", err)
	}
	if v, _ := l1.Total(); v != 10 {
		t.Fatalf("l1.Total=%d，want 10", v)
	}
	if err := l2.Add(7); err != nil {
		t.Fatalf("l2.Add: %v", err)
	}
	if v, ok := l1.Total(); !ok || v != 17 {
		t.Fatalf("跨进程追加后 l1.Total=(%d,%v)，want (17,true)", v, ok)
	}
}

// TestLedger_SumCachePersistsAcrossRestart 锁定分片求和缓存持久化：新进程实例首次 Total
// 只做 Stat、不重读分片；分片变化后仍会重读并更新。
func TestLedger_SumCachePersistsAcrossRestart(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "quota")
	l1, err := OpenLedger(dir, "node-persist")
	if err != nil {
		t.Fatalf("OpenLedger l1: %v", err)
	}
	defer l1.Close()
	if aerr := l1.Add(5); aerr != nil {
		t.Fatalf("l1.Add: %v", aerr)
	}
	if v, _ := l1.Total(); v != 5 {
		t.Fatalf("l1.Total=%d，want 5", v)
	}

	base, err := newOSStore(dir)
	if err != nil {
		t.Fatalf("newOSStore: %v", err)
	}
	cs := &countStatStore{osStore: base}
	l2, err := newLedger(cs, "node-persist")
	if err != nil {
		t.Fatalf("newLedger l2: %v", err)
	}
	defer l2.Close()
	if v, ok := l2.Total(); !ok || v != 5 {
		t.Fatalf("l2.Total=(%d,%v)，want (5,true)", v, ok)
	}
	if got := cs.reads.Load(); got != 0 {
		t.Fatalf("新实例应命中持久化求和缓存（不得重读分片）：reads=%d", got)
	}
	if cs.stats.Load() == 0 {
		t.Fatal("应 stat 校验缓存")
	}
	if aerr := l2.Add(3); aerr != nil {
		t.Fatalf("l2.Add: %v", aerr)
	}
	if v, _ := l2.Total(); v != 8 {
		t.Fatalf("追加后 l2.Total=%d，want 8", v)
	}
	if cs.reads.Load() == 0 {
		t.Fatal("分片变化后必须重读")
	}
}
