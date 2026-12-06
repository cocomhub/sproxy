// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// versions_paging_test.go 钉住 `/api/versions` 的**分页与截断契约**（2026-12-04）：
//
// 缺陷：整个版本列表一次返回，既不限流也不标注 —— `versioning.max_versions=0`（不限）时
// 响应可以无限增长；即使有上限，「只给了最近 N 个」也会被读成「只有 N 个」。
//
// 判据：`limit` 截页、`total` 给快照总量、`truncated` 明确「还有更早的」；**恰好等于边界
// 不得判截断**（truncated 的经典 off-by-one）。

import "testing"

// TestPageVersions_TruncationAndOffset 纯函数判据：切片、总量、截断与边界。
func TestPageVersions_TruncationAndOffset(t *testing.T) {
	t.Parallel()
	all := make([]VersionInfo, 5)
	for i := range all {
		all[i] = VersionInfo{VersionID: int64(100 - i)} // 已按最近在前排序
	}

	cases := []struct {
		name          string
		limit         string
		offset        string
		wantLen       int
		wantTotal     int
		wantTruncated bool
		wantOffset    int
	}{
		{"默认不截断", "", "", 5, 5, false, 0},
		{"恰好等于上限不判截断", "5", "", 5, 5, false, 0},
		{"截断", "2", "", 2, 5, true, 0},
		{"offset 跳过最近两个", "2", "2", 2, 5, true, 2},
		{"offset 到末尾", "2", "4", 1, 5, false, 4},
		{"offset 越界返回空且不截断", "2", "99", 0, 5, false, 99},
		{"非法 limit 回落默认", "abc", "", 5, 5, false, 0},
		{"limit 上限夹到 1000", "100000", "", 5, 5, false, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			page, total, truncated, offset := pageVersions(all, c.limit, c.offset)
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
