// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// shares_paging_test.go 钉住 `/api/shares` 的两条判据（2026-12-04）：
//
//  1. **确定性排序**：`share.Store.List` 遍历内存 map ⇒ 每次顺序不同，UI 每次刷新行都在跳。
//     排序键 = 创建时间倒序 + token（tie-break），保证稳定且「最新在上」。
//  2. **分页与截断**：数量没有服务端上限，之前一次全量返回、UI 无法区分「只有这些」与
//     「只给了这些」⇒ `limit`/`offset`/`total`/`truncated`（与 `/api/versions` 同口径）。

import (
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/share"
)

// orderShareTokens 取排序后的 token 序列（断言用）。
func orderShareTokens(links []*share.Link) []string {
	ordered := orderShareLinks(append([]*share.Link(nil), links...))
	out := make([]string, 0, len(ordered))
	for _, l := range ordered {
		out = append(out, l.Token)
	}
	return out
}

// TestShareListDeterministicOrder 同一批链接无论插入顺序如何，列表顺序恒定且「最新在上」。
func TestShareListDeterministicOrder(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	mk := func(token string, at time.Time) *share.Link {
		return &share.Link{Token: token, Filename: token + ".bin", Owner: "alice", CreatedAt: at, ExpiresAt: at.Add(time.Hour)}
	}
	want := []string{"c", "b", "a"} // 时间倒序

	for _, order := range [][]string{
		{"a", "b", "c"},
		{"c", "a", "b"},
		{"b", "c", "a"},
	} {
		// **创建时间按 token 固定**（a 最早、c 最新），只让插入顺序变化：
		// 排序结果必须恒为 c,b,a —— 若时间随插入位置走，测的就是排序以外的东西。
		at := map[string]time.Time{
			"a": base, "b": base.Add(time.Minute), "c": base.Add(2 * time.Minute),
		}
		links := make([]*share.Link, 0, 3)
		for _, tok := range order {
			links = append(links, mk(tok, at[tok]))
		}
		got := orderShareTokens(links)
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("插入顺序 %v ⇒ 排序结果 %v, want %v", order, got, want)
			}
		}
	}

	// 同创建时间：token 升序作 tie-break（否则同秒创建的两条会随机换位）。
	same := []*share.Link{mk("z", base), mk("a", base), mk("m", base)}
	if got := orderShareTokens(same); got[0] != "a" || got[1] != "m" || got[2] != "z" {
		t.Fatalf("同时间戳应 token 升序: %v", got)
	}
}

// TestPageShares_TruncationAndOffset 纯函数判据：切页、总量、截断与边界。
func TestPageShares_TruncationAndOffset(t *testing.T) {
	t.Parallel()
	all := make([]shareItem, 5)
	for i := range all {
		all[i] = shareItem{Token: string(rune('a' + i))}
	}
	cases := []struct {
		name          string
		limit, offset string
		wantLen       int
		wantTotal     int
		wantTruncated bool
		wantOffset    int
	}{
		{"默认不截断", "", "", 5, 5, false, 0},
		{"恰好等于上限不判截断", "5", "", 5, 5, false, 0},
		{"截断", "2", "", 2, 5, true, 0},
		{"offset 跳页", "2", "2", 2, 5, true, 2},
		{"offset 到末尾", "2", "4", 1, 5, false, 4},
		{"offset 越界", "2", "99", 0, 5, false, 99},
		{"非法 limit 回落默认", "abc", "", 5, 5, false, 0},
		{"limit 上限夹取", "100000", "", 5, 5, false, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			page, total, truncated, offset := pageShares(all, c.limit, c.offset)
			if len(page) != c.wantLen || total != c.wantTotal || truncated != c.wantTruncated || offset != c.wantOffset {
				t.Fatalf("got len=%d total=%d truncated=%v offset=%d, want len=%d total=%d truncated=%v offset=%d",
					len(page), total, truncated, offset, c.wantLen, c.wantTotal, c.wantTruncated, c.wantOffset)
			}
			if page == nil {
				t.Fatal("page 必须非 nil（JSON 序列化应为 [] 而不是 null）")
			}
		})
	}
}
