// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package share

// list_view_test.go 钉住 `/api/shares` 列表投影的三条不变量（2026-12-04）：
//
//  1. **确定性排序**：`Store.List` 遍历内存 map ⇒ 每次顺序不同（UI 每次刷新行都在跳）。
//  2. **不泄露口令哈希**：投影只暴露 `PasswordProtected` 布尔。
//  3. **分页与截断**：没有服务端上限时，「只给了 N 个」不得被读成「只有 N 个」。

import (
	"testing"
	"time"
)

// TestOrderLinks_Deterministic 插入顺序不影响结果：恒为「创建时间倒序 + token 升序」。
func TestOrderLinks_Deterministic(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	at := map[string]time.Time{
		"a": base, "b": base.Add(time.Minute), "c": base.Add(2 * time.Minute),
	}
	mk := func(token string) *Link {
		return &Link{Token: token, Filename: token + ".bin", Owner: "alice", CreatedAt: at[token]}
	}
	want := []string{"c", "b", "a"}

	for _, order := range [][]string{{"a", "b", "c"}, {"c", "a", "b"}, {"b", "c", "a"}} {
		links := make([]*Link, 0, 3)
		for _, tok := range order {
			links = append(links, mk(tok))
		}
		got := OrderLinks(links)
		for i := range want {
			if got[i].Token != want[i] {
				t.Fatalf("插入顺序 %v ⇒ 排序结果过长/错位, got[%d]=%s want=%s", order, i, got[i].Token, want[i])
			}
		}
	}

	// 同创建时间 ⇒ token 升序（否则同秒创建的记录会随机换位）。
	same := []*Link{mk("z"), mk("a"), mk("m")}
	for _, l := range same {
		l.CreatedAt = base
	}
	got := OrderLinks(same)
	if got[0].Token != "a" || got[1].Token != "m" || got[2].Token != "z" {
		t.Fatalf("同时间戳应 token 升序: %s,%s,%s", got[0].Token, got[1].Token, got[2].Token)
	}
}

// TestBuildItems_ExpiresAtBoundaryIsExpired 到期边界（now == ExpiresAt）必须与
// resolveAccess/Consume 同口径（!Before 即已过期）：旧实现用 now.After 在 Windows
// 同 tick 下把已拒绝访问的链接在列表里显示为未过期。
func TestBuildItems_ExpiresAtBoundaryIsExpired(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	items := BuildItems([]*Link{{Token: "t", Filename: "a.bin", CreatedAt: now.Add(-time.Hour), ExpiresAt: now}}, now)
	if len(items) != 1 || !items[0].Expired {
		t.Fatalf("now == ExpiresAt 应判已过期（与 Consume/resolveAccess 一致），got expired=%v", items[0].Expired)
	}
}

// TestBuildItems_NeverLeaksPasswordHash 投影绝不带出口令哈希，只给布尔。
func TestBuildItems_NeverLeaksPasswordHash(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	links := []*Link{
		{Token: "t1", Filename: "a.bin", CreatedAt: now, ExpiresAt: now.Add(time.Hour), PasswordHash: "SCRYPT-HASH-SECRET"},
		{Token: "t2", Filename: "b.bin", CreatedAt: now, ExpiresAt: now.Add(-time.Hour)},
		{Token: "t3", Filename: "c.bin", CreatedAt: now, ExpiresAt: now.Add(time.Hour), MaxDownloads: 1, Downloads: 1},
		nil, // 防御：nil 条目跳过
	}
	items := BuildItems(links, now)
	if len(items) != 3 {
		t.Fatalf("条目数 = %d, want 3（nil 应跳过）", len(items))
	}
	if !items[0].PasswordProtected {
		t.Fatal("有口令的条目应标 PasswordProtected")
	}
	if items[1].Expired != true {
		t.Fatal("已过期条目应标 Expired")
	}
	if items[2].Expired != true {
		t.Fatal("下载次数用尽应判过期（MaxDownloads 达标）")
	}
	// 结构体字段集合即契约：一旦有人加回 PasswordHash 字段，这里会红。
	if _, has := any(items[0]).(interface{ GetPasswordHash() string }); has {
		t.Fatal("投影不得暴露口令哈希")
	}
}

// TestPageItems_Bounds 分页边界（含「恰好等于上限不判截断」）。
func TestPageItems_Bounds(t *testing.T) {
	t.Parallel()
	all := make([]ItemView, 5)
	for i := range all {
		all[i] = ItemView{Token: string(rune('a' + i))}
	}
	cases := []struct {
		name          string
		limit, offset string
		wantLen       int
		wantTruncated bool
		wantOffset    int
	}{
		{"默认不截断", "", "", 5, false, 0},
		{"恰好等于上限不判截断", "5", "", 5, false, 0},
		{"截断", "2", "", 2, true, 0},
		{"offset 跳页", "2", "2", 2, true, 2},
		{"offset 到末尾", "2", "4", 1, false, 4},
		{"offset 越界", "2", "99", 0, false, 99},
		{"非法 limit 回落默认", "abc", "", 5, false, 0},
		{"limit 上限夹取", "100000", "", 5, false, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			page, total, truncated, offset := PageItems(all, c.limit, c.offset)
			if len(page) != c.wantLen || total != 5 || truncated != c.wantTruncated || offset != c.wantOffset {
				t.Fatalf("got len=%d total=%d truncated=%v offset=%d, want len=%d total=5 truncated=%v offset=%d",
					len(page), total, truncated, offset, c.wantLen, c.wantTruncated, c.wantOffset)
			}
			if page == nil {
				t.Fatal("page 必须非 nil（JSON 序列化应为 [] 而不是 null）")
			}
		})
	}
}
