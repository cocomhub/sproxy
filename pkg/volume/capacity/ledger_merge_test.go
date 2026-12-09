// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package capacity

import (
	"os"
	"runtime"
	"testing"
)

// TestMergeLegacyShards_FoldsDeadHostShard 锁定旧 hostname-PID 分片合并：
// 日志先记录 total/names，Total 加 total 且跳过旧名；旧文件随后删除。
func TestMergeLegacyShards_FoldsDeadHostShard(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("PID 存活判定仅 Linux 实现")
	}
	host, err := os.Hostname()
	if err != nil || host == "" {
		t.Skip("hostname unavailable")
	}
	dir := t.TempDir()
	st, err := newOSStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	node := host + "-slot-0"
	l, err := newLedger(st, node)
	if err != nil {
		t.Fatal(err)
	}
	old := host + "-999999"
	oldShard := ledgerShardPrefix + old + ledgerShardSuffix
	oldSnap := ledgerSnapPrefix + old
	if err := st.writeAtomic(oldShard, []byte("10\n")); err != nil {
		t.Fatal(err)
	}
	if err := st.writeAtomic(oldSnap, []byte("5\n")); err != nil {
		t.Fatal(err)
	}
	if err := st.writeAtomic(ledgerIndexName, []byte(oldShard+"\n")); err != nil {
		t.Fatal(err)
	}
	if err := l.mergeLegacyShards(); err != nil {
		t.Fatalf("mergeLegacyShards: %v", err)
	}
	total, ok := l.Total()
	if !ok || total != 15 {
		t.Fatalf("Total = %d ok=%v, want 15", total, ok)
	}
	if _, ok, _ := st.readFile(oldShard); ok {
		t.Fatal("旧 shard 应被删除")
	}
	if _, ok, _ := st.readFile(oldSnap); ok {
		t.Fatal("旧 snap 应被删除")
	}
	// 合并日志必须存在，后续重启不会双计。
	if _, ok, _ := st.readFile(mergeJournalName(node)); !ok {
		t.Fatal("合并日志应存在")
	}
	// 重启（同一 store）后仅凭合并日志仍应读到 15（旧分片已删、无二次计数）。
	l2, lerr := newLedger(st, node)
	if lerr != nil {
		t.Fatal(lerr)
	}
	if total2, ok2 := l2.Total(); !ok2 || total2 != 15 {
		t.Fatalf("重启后 Total = %d ok=%v, want 15", total2, ok2)
	}
}

func TestMergeJournal_SkipsOldShardsWithoutDoubleCount(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	st, err := newOSStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	l, err := newLedger(st, "node")
	if err != nil {
		t.Fatal(err)
	}
	oldShard := ledgerShardPrefix + "old-1" + ledgerShardSuffix
	oldSnap := ledgerSnapPrefix + "old-1"
	if err := st.writeAtomic(oldShard, []byte("10\n")); err != nil {
		t.Fatal(err)
	}
	if err := st.writeAtomic(oldSnap, []byte("5\n")); err != nil {
		t.Fatal(err)
	}
	if err := st.writeAtomic(ledgerIndexName, []byte(oldShard+"\n")); err != nil {
		t.Fatal(err)
	}
	journal := []byte(`{"entries":[{"names":["` + oldShard + `","` + oldSnap + `"],"total":15}]}`)
	if err := st.writeAtomic(mergeJournalName("node"), journal); err != nil {
		t.Fatal(err)
	}
	got, ok := l.Total()
	if !ok || got != 15 {
		t.Fatalf("Total = %d ok=%v, want 15（旧分片应跳过、只加日志 total）", got, ok)
	}
}
