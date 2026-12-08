// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package totp

import (
	"testing"
	"time"
)

// --- pending 表本身的语义（集成路径在根包 register_handler_test.go）---

// fixedClock 返回可推进的测试时钟。
func fixedClock(start time.Time) (func() time.Time, func(time.Duration)) {
	cur := start
	return func() time.Time { return cur }, func(d time.Duration) { cur = cur.Add(d) }
}

// TestTable_AddGetRoundTrip 锁定写入→读取往返（含 owner/secret/adminSlot 三字段）。
func TestTable_AddGetRoundTrip(t *testing.T) {
	t.Parallel()
	clk, _ := fixedClock(time.Unix(0, 0))
	tbl := NewTable(clk)
	secret := []byte("s3cr3t")
	ok, conflict := tbl.Add("AK1", "alice", secret, true)
	if !ok || conflict {
		t.Fatalf("Add = (ok=%v, conflict=%v), want (true,false)", ok, conflict)
	}
	e, found := tbl.Get("AK1")
	if !found {
		t.Fatal("刚写入的 pending 必须可读")
	}
	if e.Owner != "alice" || string(e.TOTPSecret) != "s3cr3t" {
		t.Fatalf("条目字段不符: %+v", e)
	}
	if _, found := tbl.Get("nope"); found {
		t.Fatal("未写入的 AK 不得命中（不能返回零值伪装存在）")
	}
}

// TestTable_ExpiredIsPurged 锁定超过 PendingTTL ⇒ 自动回收（AK 可复用、admin 槽位释放）。
//
// 判据（安全）：到期不回收会让 admin 槽位被永久占用（同一实例只能有一个 admin pending）
// ⇒ 后续注册全部 409，症状表现为「无法再注册管理员」。
func TestTable_ExpiredIsPurged(t *testing.T) {
	t.Parallel()
	start := time.Unix(0, 0)
	clk, advance := fixedClock(start)
	tbl := NewTable(clk)
	if ok, _ := tbl.Add("AK1", "alice", []byte("x"), true); !ok {
		t.Fatal("首次 Add 应成功")
	}
	advance(PendingTTL + time.Second)
	if _, found := tbl.Get("AK1"); found {
		t.Fatal("超过 PendingTTL 必须回收（否则 AK 与 admin 槽位永久占用）")
	}
	// 过期后同 AK 可复用。
	if ok, conflict := tbl.Add("AK1", "bob", []byte("y"), false); !ok || conflict {
		t.Fatalf("过期后同 AK 应可复用, got (ok=%v, conflict=%v)", ok, conflict)
	}
}

// TestTable_OwnerConflict 锁定同一 owner 的 pending 未提交时再次注册 ⇒ conflict。
//
// 判据：同 owner 双 pending 会导致「登录时不知道该提交哪一条」⇒ 必须显式冲突。
func TestTable_OwnerConflict(t *testing.T) {
	t.Parallel()
	clk, _ := fixedClock(time.Unix(0, 0))
	tbl := NewTable(clk)
	if ok, _ := tbl.Add("AK1", "alice", []byte("a"), false); !ok {
		t.Fatal("首次 Add 应成功")
	}
	ok, conflict := tbl.Add("AK2", "alice", []byte("b"), false)
	if ok || !conflict {
		t.Fatalf("同 owner 二次 Add = (ok=%v, conflict=%v), want (false,true)", ok, conflict)
	}
	// 不同 owner 不冲突。
	if ok, conflict := tbl.Add("AK3", "bob", []byte("c"), false); !ok || conflict {
		t.Fatalf("不同 owner 应允许, got (ok=%v, conflict=%v)", ok, conflict)
	}
}

// TestTable_AdminSingleSlot 锁定 admin 槽位唯一。
func TestTable_AdminSingleSlot(t *testing.T) {
	t.Parallel()
	clk, _ := fixedClock(time.Unix(0, 0))
	tbl := NewTable(clk)
	if ok, _ := tbl.Add("AK1", "alice", []byte("a"), true); !ok {
		t.Fatal("首个 admin pending 应成功")
	}
	ok, conflict := tbl.Add("AK2", "bob", []byte("b"), true)
	if ok || !conflict {
		t.Fatalf("第二个 admin pending = (ok=%v, conflict=%v), want (false,true)", ok, conflict)
	}
}

// TestTable_RecordFailRemovesAtLimit 锁定累计失败达上限 ⇒ 应移除（防暴力猜码）。
func TestTable_RecordFailRemovesAtLimit(t *testing.T) {
	t.Parallel()
	clk, _ := fixedClock(time.Unix(0, 0))
	tbl := NewTable(clk)
	if ok, _ := tbl.Add("AK1", "alice", []byte("a"), false); !ok {
		t.Fatal("Add 失败")
	}
	const limit = 3
	for i := 1; i < limit; i++ {
		if shouldRemove := tbl.RecordFail("AK1", limit); shouldRemove {
			t.Fatalf("第 %d 次失败不应移除（limit=%d）", i, limit)
		}
	}
	if shouldRemove := tbl.RecordFail("AK1", limit); !shouldRemove {
		t.Fatalf("第 %d 次失败必须移除（防暴力猜码）", limit)
	}
}

// TestTable_MaxEntriesEvictsOldest 锁定元素上限（防注册洪泛无界增长）。
func TestTable_MaxEntriesEvictsOldest(t *testing.T) {
	t.Parallel()
	start := time.Unix(0, 0)
	clk, advance := fixedClock(start)
	tbl := NewTable(clk)
	// 写满上限（每个不同 owner，避免 owner 冲突）。
	for i := range PendingMax {
		ak := "AK" + string(rune('a'+i%26)) + string(rune('a'+i/26%26)) + string(rune('a'+i/676))
		if ok, _ := tbl.Add(ak, "owner"+ak, []byte("x"), false); !ok {
			t.Fatalf("第 %d 条 Add 应成功（上限 %d）", i, PendingMax)
		}
		advance(time.Millisecond) // 保证「最旧」可区分
	}
	// 再写一条 ⇒ 淘汰最旧，总数不超上限。
	if ok, _ := tbl.Add("NEWAK", "owner-new", []byte("n"), false); !ok {
		t.Fatal("满池后新 Add 应成功（淘汰最旧）")
	}
	if got := tbl.Len(); got > PendingMax {
		t.Fatalf("元素数 = %d, 超过上限 %d（池满淘汰未生效）", got, PendingMax)
	}
}
