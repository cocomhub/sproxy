// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package capacity

// ledger_merge_helpers_test.go 逐个锁住「旧分片合并」的判定函数。
//
// 为什么这些纯函数值得单独测：合并的语义是**把旧 hostname-PID 分片折叠进合并日志，
// 且绝不允许双计或误合并活进程**。整条链路（mergeLegacyShards）只在 Linux 上跑 PID
// 存活判定，其余平台保守跳过 —— 于是这些判定分支在 CI 的多数平台上是 0% 覆盖，
// 一旦改错（例如把 "-slot-" 当旧分片、或把同主机另一个活进程的分片折叠进来），
// 症状是**配额账目直接错**，而不是报错。

import (
	"encoding/json"
	"os"
	"runtime"
	"strconv"
	"testing"
)

// TestLegacyLedgerNode_ParsesBothLegacyForms：两种旧形态可解析，其它一律 false。
func TestLegacyLedgerNode_ParsesBothLegacyForms(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   string
		node string
		ok   bool
	}{
		{ledgerSnapPrefix + "host-123", "host-123", true},
		{ledgerShardPrefix + "host-123" + ledgerShardSuffix, "host-123", true},
		{ledgerSnapPrefix, "", true},                // 空前缀：形态上仍是 snap
		{ledgerIndexName, "", false},                // 索引文件不是分片
		{ledgerShardPrefix + "host-123", "", false}, // 缺 .log 后缀
		{"unrelated.txt", "", false},
	}
	for _, tc := range cases {
		node, ok := legacyLedgerNode(tc.in)
		if ok != tc.ok || node != tc.node {
			t.Fatalf("legacyLedgerNode(%q) = (%q,%v), want (%q,%v)", tc.in, node, ok, tc.node, tc.ok)
		}
	}
}

// TestLegacyPID_RequiresPositiveNumericSuffix：末尾段必须是正整数，否则视为非旧形态。
func TestLegacyPID_RequiresPositiveNumericSuffix(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in  string
		pid int
		ok  bool
	}{
		{"host-123", 123, true},
		{"host-name-42", 42, true},
		{"host-slot-0", 0, false}, // slot 形态末尾 0 ⇒ pid>0 不成立 ⇒ 不当旧分片
		{"host-", 0, false},
		{"host-abc", 0, false},
		{"host", 0, false},
	}
	for _, tc := range cases {
		pid, ok := legacyPID(tc.in)
		if ok != tc.ok || pid != tc.pid {
			t.Fatalf("legacyPID(%q) = (%d,%v), want (%d,%v)", tc.in, pid, ok, tc.pid, tc.ok)
		}
	}
}

// TestLedgerNodeHost_StripsSlotAndPID：稳定槽位与旧 PID 形态都归一到 host。
func TestLedgerNodeHost_StripsSlotAndPID(t *testing.T) {
	t.Parallel()
	cases := []struct{ in, host string }{
		{"host-slot-3", "host"},
		{"host-123", "host"},
		{"host", "host"},
		{"host-a-42", "host-a"}, // 去掉数字段
		{"host-a", "host-a"},    // 非数字后缀视为完整 hostname
	}
	for _, tc := range cases {
		if got := ledgerNodeHost(tc.in); got != tc.host {
			t.Fatalf("ledgerNodeHost(%q) = %q, want %q", tc.in, got, tc.host)
		}
	}
}

// TestJournalHas_RequiresExactNameSet：日志条目必须与候选名**集合相等**才算已录入。
//
// 若比较写成「包含任一」或「长度相同即命中」，会让后半段分片漏录 ⇒ 下次重启时
// 旧文件已删、Total 却少了这部分（账目永久偏小）。
func TestJournalHas_RequiresExactNameSet(t *testing.T) {
	t.Parallel()
	entry := mergeEntry{Names: []string{"a", "b"}, Total: 7}
	j := mergeJournal{Entries: []mergeEntry{entry}}

	if !journalHas(j, []string{"b", "a"}) {
		t.Fatal("集合相等（顺序无关）必须命中")
	}
	if journalHas(j, []string{"a"}) {
		t.Fatal("候选名更少时不得命中（长度不同）")
	}
	if journalHas(j, []string{"a", "b", "c"}) {
		t.Fatal("候选名更多时不得命中（长度不同）")
	}
	if journalHas(j, []string{"a", "c"}) {
		t.Fatal("长度相同但成员不同不得命中")
	}
	if journalHas(mergeJournal{}, []string{"a"}) {
		t.Fatal("空日志不得命中")
	}
}

// TestCollectLegacyByNode_FiltersEveryRejectedShape：每种「不该合并」的形态都不得入选。
func TestCollectLegacyByNode_FiltersEveryRejectedShape(t *testing.T) {
	t.Parallel()
	const host = "myhost"
	self := strconv.Itoa(os.Getpid())

	names := []string{
		// 应被拒绝：
		ledgerIndexName, // 索引文件
		"unrelated.txt", // 非分片形态
		ledgerShardPrefix + host + "-slot-0" + ledgerShardSuffix,  // 稳定槽位（新形态）
		ledgerShardPrefix + host + "-" + self + ledgerShardSuffix, // 本进程
		ledgerShardPrefix + "otherhost-4242" + ledgerShardSuffix,  // 其它主机
		ledgerShardPrefix + host + "-abc" + ledgerShardSuffix,     // 末尾非 PID
		// 应被接受（PID 极大，linux 上必然不存在；其它平台由 processAlive 保守拒绝）：
		ledgerShardPrefix + host + "-4194303" + ledgerShardSuffix,
		ledgerSnapPrefix + host + "-4194303",
		// 带目录前缀的原始名（远程 FS 形态）：basename 参与判定，原始名原样保留。
		"nested/" + ledgerShardPrefix + host + "-4194303" + ledgerShardSuffix,
	}

	got := collectLegacyByNode(names, host)
	for _, bad := range []string{ledgerIndexName, host + "-slot-0", host + "-" + self, "otherhost-4242", host + "-abc"} {
		if _, hit := got[bad]; hit {
			t.Fatalf("%s 不得被收集（合并 = 配额账目错误）", bad)
		}
	}

	if runtime.GOOS != "linux" {
		// 非 Linux：processAlive 保守返回 true ⇒ 一个都不合并（宁可不合并，不误合并活进程）。
		if len(got) != 0 {
			t.Fatalf("非 Linux 平台不得合并任何旧分片，got %+v", got)
		}
		return
	}
	raws := got[host+"-4194303"]
	if len(raws) != 3 {
		t.Fatalf("死进程分片应全部收集（含 snap 与目录前缀形态），got %+v", got)
	}
	hasNested := false
	for _, r := range raws {
		if r == "nested/"+ledgerShardPrefix+host+"-4194303"+ledgerShardSuffix {
			hasNested = true
		}
	}
	if !hasNested {
		t.Fatalf("目录前缀形态的**原始名**必须原样保留（删除时需要它），got %+v", raws)
	}
}

// TestLegacyShardTotal_SumsSnapAndShardIgnoringOthers：只累加 snap 数值与 shard 行和。
func TestLegacyShardTotal_SumsSnapAndShardIgnoringOthers(t *testing.T) {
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
	snap := ledgerSnapPrefix + "host-9"
	shard := ledgerShardPrefix + "host-9" + ledgerShardSuffix
	if err := st.writeAtomic(snap, []byte("11\n")); err != nil {
		t.Fatal(err)
	}
	if err := st.writeAtomic(shard, []byte("2\n3\n")); err != nil {
		t.Fatal(err)
	}
	unrelated := "unrelated.txt"
	if err := st.writeAtomic(unrelated, []byte("999\n")); err != nil {
		t.Fatal(err)
	}

	got := legacyShardTotal(l, []string{snap, shard, unrelated, "nested/" + shard, "missing-snap"})
	// 判定**只看 basename**（形态识别），实际读数用**原始名**（跨目录 store 才读得到）：
	// missing-snap / unrelated 不匹配前缀 ⇒ 不参与；`nested/<shard>` 在 osStore 下不存在 ⇒ 计 0。
	if got != 11+5 {
		t.Fatalf("legacyShardTotal = %d, want %d（snap 11 + shard 5）", got, 11+5)
	}
}

// TestProcessAlive_SelfAliveAndImpossiblePIDDead：自进程必然存活；极端 PID 在 Linux 必然不存在。
func TestProcessAlive_SelfAliveAndImpossiblePIDDead(t *testing.T) {
	t.Parallel()
	if !processAlive(os.Getpid()) {
		t.Fatal("当前进程必须被判为存活（否则会把本机活分片折叠掉）")
	}
	if runtime.GOOS != "linux" {
		if !processAlive(4194303) {
			t.Fatal("非 Linux 平台必须保守返回 true（宁可不合并，不误合并）")
		}
		return
	}
	if processAlive(4194303) {
		t.Fatal("极端 PID 在 Linux 上应判为已退出（/proc 无该目录）")
	}
}

// TestReadMergeJournalForMerge_MissingCorruptValid：缺失 ⇒ 空日志；损坏 ⇒ 报错
// （fail-closed：宁可本轮不合并，也不能把损坏日志当成「已录入」而删旧分片）。
func TestReadMergeJournalForMerge_MissingCorruptValid(t *testing.T) {
	t.Parallel()
	st, err := newOSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	l, err := newLedger(st, "node")
	if err != nil {
		t.Fatal(err)
	}

	j, rerr := l.readMergeJournalForMerge()
	if rerr != nil || len(j.Entries) != 0 {
		t.Fatalf("缺失时返回空日志: entries=%d err=%v", len(j.Entries), rerr)
	}

	name := mergeJournalName("node")
	if err := st.writeAtomic(name, []byte("{not json")); err != nil {
		t.Fatal(err)
	}
	_, cerr := l.readMergeJournalForMerge()
	if cerr == nil {
		t.Fatal("损坏日志必须报错（不得静默当成空日志）")
	}

	good := mergeJournal{Entries: []mergeEntry{{Names: []string{"a"}, Total: 3}}}
	b, merr := json.Marshal(good)
	if merr != nil {
		t.Fatal(merr)
	}
	if err := st.writeAtomic(name, b); err != nil {
		t.Fatal(err)
	}
	j, rerr = l.readMergeJournalForMerge()
	if rerr != nil || len(j.Entries) != 1 || j.Entries[0].Total != 3 {
		t.Fatalf("合法日志应可解析: %+v err=%v", j, rerr)
	}
}

// TestMergeLegacyShards_NoopOnNonLinux：非 Linux 平台保守跳过（进程存活不可判定）。
func TestMergeLegacyShards_NoopOnNonLinux(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "linux" {
		t.Skip("本用例锁定非 Linux 的「保守跳过」分支")
	}
	st, err := newOSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	l, err := newLedger(st, "node")
	if err != nil {
		t.Fatal(err)
	}
	if merr := l.mergeLegacyShards(); merr != nil {
		t.Fatalf("非 Linux 应静默跳过: %v", merr)
	}
	if _, ok, _ := st.readFile(mergeJournalName("node")); ok {
		t.Fatal("保守跳过时不得写合并日志")
	}
}
