// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package capacity

import (
	"os"
	"runtime"
	"strconv"
	"strings"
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
	// 旧分片折叠由**宿主机级**跨进程单飞锁把关（`acquireLedgerMergeLock`：同主机只允许
	// 一个进程做合并，其它进程按设计直接返回 nil、本轮不合并）。CI 上 `go test ./...`
	// 的多个测试二进制并行，别的包可能正持有该锁 ⇒ 这里「环境条件不成立」而非合并缺陷。
	//
	// 2026-12-31 实测（非确定性，见 #2719 的 CI 首轮）：`ledger_merge_test.go:56:
	// 旧 shard 应被删除` —— 而 `Total == 15` 仍通过（读路径直接读旧分片，掩盖了「根本没
	// 合并」）。不先探锁就无法区分「合并失败」与「被别的进程拿走合并权」。
	if !acquireLedgerMergeLock() {
		t.Skip("宿主机级合并锁被其它测试进程持有（跨进程 single-flight，环境条件不成立）")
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
	// PID 必须**保证不存在**：此前硬编码 999999，CI runner 上该 PID 真实存在时
	// `processAlive` 判活 ⇒ 分片不被收集 ⇒ 「旧 shard 应被删除」红（2026-12-13 实测）。
	old := host + "-" + deadPID(t)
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

// deadPID 返回一个**当前不存在**的 PID（Linux）。
//
// 优先级：`/proc/sys/kernel/pid_max`（内核只在 < pid_max 范围内分配 ⇒ pid_max 本身
// 永不存活）；读不到时从 4194303 向下探测 `/proc/<pid>` 直到不存在。
func deadPID(t *testing.T) string {
	t.Helper()
	if b, err := os.ReadFile("/proc/sys/kernel/pid_max"); err == nil {
		if n, cerr := strconv.Atoi(strings.TrimSpace(string(b))); cerr == nil && n > 1 {
			return strconv.Itoa(n)
		}
	}
	for pid := 4194303; pid > 1024; pid-- {
		if _, err := os.Stat("/proc/" + strconv.Itoa(pid)); err != nil {
			return strconv.Itoa(pid)
		}
	}
	t.Fatal("找不到可用的「不存在 PID」用于夹具（/proc 探测失败）")
	return ""
}
