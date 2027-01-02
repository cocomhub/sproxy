// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package authstate

// state_gaps_test.go 补齐认证运行期状态剩余分支（此前 `Obtain`/`LockedUntil` 0%、`Add` 47.1%）：
//   - NoncePool：`Add` 的**惰性清理过期项**与**池满淘汰**（最早过期、同到期按 nonce 字典序，
//     结果确定）；`Obtain` 包装；`Now` 未注入时钟回落 time.Now；`Clear`/空 AK 边界；
//   - FailTracker：空 AK 不登记；已锁定期间再失败保持锁定；`limit<=0` 默认 5；
//     `pruneExpiredEntries` 清过期 / 仍满淘汰任意一条（上限钳制）；`LockedUntil` 与 `Clear`。

import (
	"testing"
	"time"
)

// TestNoncePool_AddBranchesAndObtain：惰性清理、池满淘汰（最早过期 + 同到期字典序）、Obtain、Now 回落。
func TestNoncePool_AddBranchesAndObtain(t *testing.T) {
	t.Parallel()

	// Now 未注入时钟 ⇒ 回落 time.Now（非零）。
	if got := NewNoncePool(nil).Now(); got.IsZero() {
		t.Fatal("未注入时钟时 Now 应返回当前时间（非零）")
	}

	// ① 惰性清理：Add 前先清掉已过期项。
	{
		now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
		p := NewNoncePool(func() time.Time { return now })
		p.ttl = time.Minute
		p.AddFor("old", "ip1")
		now = now.Add(2 * time.Minute) // old 过期
		p.AddFor("fresh", "ip1")
		if p.Size() != 1 {
			t.Fatalf("Add 应惰性清理过期项，Size=%d want 1", p.Size())
		}
		if _, ok := p.m["old"]; ok {
			t.Fatal("过期条目应已被清理")
		}
	}

	// ② 池满淘汰：最早过期者被删（不同到期时间）。
	{
		now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
		p := NewNoncePool(func() time.Time { return now })
		p.max = 2
		p.ttl = time.Minute
		p.AddFor("k1", "ip")
		now = now.Add(time.Second)
		p.AddFor("k2", "ip")
		now = now.Add(time.Second)
		p.AddFor("k3", "ip")
		if p.Size() != 2 {
			t.Fatalf("池满应淘汰一条，Size=%d", p.Size())
		}
		if _, ok := p.m["k1"]; ok {
			t.Fatal("应淘汰最早到期的 k1")
		}
		for _, k := range []string{"k2", "k3"} {
			if _, ok := p.m[k]; !ok {
				t.Fatalf("%s 应保留", k)
			}
		}
	}

	// ③ 同批注入（expiresAt 相同）：按 nonce 字典序最小者淘汰（确定性）。
	{
		now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
		p := NewNoncePool(func() time.Time { return now })
		p.max = 2
		p.ttl = time.Minute
		p.AddFor("b", "ip")
		p.AddFor("a", "ip")
		p.AddFor("c", "ip") // 满：a、b 同到期 ⇒ 淘汰字典序更小的 a
		if _, ok := p.m["a"]; ok {
			t.Fatal("同到期应淘汰字典序最小者 a")
		}
		if _, ok := p.m["b"]; !ok {
			t.Fatal("b 应保留")
		}
		if _, ok := p.m["c"]; !ok {
			t.Fatal("新条目 c 应写入")
		}
	}

	// ④ Obtain 包装：有效返回 (过期, true)；未知/错 IP 都 false 且单次消费即删。
	{
		now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
		p := NewNoncePool(func() time.Time { return now })
		exp := p.AddFor("n1", "ip1")
		if got, ok := p.Obtain("n1", "ip1"); !ok || !got.Equal(exp) {
			t.Fatalf("Obtain 有效应返回 (exp,true)，got (%v,%v)", got, ok)
		}
		if _, ok := p.Obtain("n1", "ip1"); ok {
			t.Fatal("已消费 nonce 再 Obtain 应 false")
		}
		p.AddFor("n2", "ip1")
		if _, ok := p.Obtain("n2", "wrong-ip"); ok {
			t.Fatal("IP 不匹配应 false")
		}
		if p.Size() != 0 {
			t.Fatalf("IP 不匹配也应消费（单次使用），Size=%d", p.Size())
		}
		if _, ok := p.Obtain("unknown", "ip"); ok {
			t.Fatal("未知 nonce 应 false")
		}
	}
}

// TestFailTracker_RemainingBranches：空 AK / 锁定态维持 / limit 默认值 / 修剪与淘汰 / LockedUntil / Clear。
func TestFailTracker_RemainingBranches(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	const window = 15 * time.Minute

	// 空 AK 不登记；Clear 空 AK no-op。
	tr := NewFailTracker()
	if tr.RecordFailure("", 5, window, now) {
		t.Fatal("空 AK 不应登记失败")
	}
	tr.Clear("")
	if len(tr.m) != 0 {
		t.Fatal("空 AK RecordFailure/Clear 不应写入 map")
	}

	// LockedUntil：未知 AK 为零值；limit<=0 默认 5 次触发锁定；锁定期间再失败保持锁定。
	if got := tr.LockedUntil("nobody"); !got.IsZero() {
		t.Fatalf("未知 AK LockedUntil 应为零值，got %v", got)
	}
	for i := range 4 {
		if tr.RecordFailure("ak1", 0, window, now) {
			t.Fatalf("第 %d 次失败不应触发锁定（limit<=0 默认 5）", i+1)
		}
	}
	if !tr.RecordFailure("ak1", 0, window, now) {
		t.Fatal("第 5 次失败应触发锁定（limit<=0 默认 5）")
	}
	locked := tr.LockedUntil("ak1")
	if locked.IsZero() || !locked.Equal(now.Add(window)) {
		t.Fatalf("LockedUntil=%v want %v", locked, now.Add(window))
	}
	if !tr.IsLocked("ak1", now.Add(time.Minute)) {
		t.Fatal("锁定窗口内 IsLocked 应 true")
	}
	// 已锁定期间再失败 ⇒ 维持锁定并返回 true（不重复累加/顺延）。
	if !tr.RecordFailure("ak1", 0, window, now.Add(time.Minute)) {
		t.Fatal("已锁定期间再失败应返回 true（维持锁定）")
	}
	if got := tr.LockedUntil("ak1"); !got.Equal(locked) {
		t.Fatalf("锁定截止不应被顺延: %v want %v", got, locked)
	}
	// Clear 后解锁。
	tr.Clear("ak1")
	if got := tr.LockedUntil("ak1"); !got.IsZero() {
		t.Fatalf("Clear 后 LockedUntil 应为零值，got %v", got)
	}

	// pruneExpiredEntries：满额且有过期条目 ⇒ 清理过期后插入新条目。
	{
		tr := &FailTracker{m: make(map[string]*failEntry, MaxFailTrackerEntries)}
		expired := now.Add(-time.Minute)
		for i := range MaxFailTrackerEntries {
			tr.m[time.Duration(i).String()] = &failEntry{lockedUntil: expired}
		}
		tr.RecordFailure("new-ak", 5, window, now)
		if len(tr.m) != 1 {
			t.Fatalf("满额时过期条目应被清理，只留新条目，len=%d", len(tr.m))
		}
		if _, ok := tr.m["new-ak"]; !ok {
			t.Fatal("新 AK 应被登记")
		}
	}

	// pruneExpiredEntries：满额但**无**过期条目（lockedUntil 零值不视为过期）⇒ 淘汰任意一条后插入。
	{
		tr := &FailTracker{m: make(map[string]*failEntry, MaxFailTrackerEntries)}
		for i := range MaxFailTrackerEntries {
			tr.m[time.Duration(i).String()] = &failEntry{} // 未锁定的失败计数条目
		}
		tr.RecordFailure("new-ak", 5, window, now)
		if len(tr.m) != MaxFailTrackerEntries {
			t.Fatalf("仍满时应淘汰一条再插入，len=%d want %d", len(tr.m), MaxFailTrackerEntries)
		}
		if _, ok := tr.m["new-ak"]; !ok {
			t.Fatal("新 AK 应被登记")
		}
	}
}
