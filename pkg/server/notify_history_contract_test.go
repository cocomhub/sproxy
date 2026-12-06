// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// notify_history_contract_test.go 钉住 `/api/notify/history` 的**结果完整性契约**（2026-12-04）：
//
// 缺陷：响应只要 `entries`，`limit` 截断**不标注** ⇒ UI 把「只给了最近 N 条」当成「全部」。
// 修法：`total` + `truncated`，并由前端消费（`notify-console.js#historyNotice`）。

import (
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/notify"
)

// TestSliceNotifyHistory_ReportsTruncation 纯函数判据：截断必须可被识别，空集合必须是 `[]`。
func TestSliceNotifyHistory_ReportsTruncation(t *testing.T) {
	t.Parallel()
	all := make([]notify.HistoryEntry, 5)
	for i := range all {
		all[i] = notify.HistoryEntry{Action: "x"}
	}

	cases := []struct {
		name          string
		all           []notify.HistoryEntry
		limit         int
		wantLen       int
		wantTotal     int
		wantTruncated bool
	}{
		{"未截断", all, 10, 5, 5, false},
		{"恰好等于上限（不得判截断）", all, 5, 5, 5, false},
		{"截断", all, 2, 2, 5, true},
		{"空历史", nil, 10, 0, 0, false},
		{"limit=0 视为不截断", all, 0, 5, 5, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			entries, total, truncated := sliceNotifyHistory(c.all, c.limit)
			if len(entries) != c.wantLen || total != c.wantTotal || truncated != c.wantTruncated {
				t.Fatalf("got len=%d total=%d truncated=%v, want len=%d total=%d truncated=%v",
					len(entries), total, truncated, c.wantLen, c.wantTotal, c.wantTruncated)
			}
			if entries == nil {
				t.Fatal("entries 必须非 nil（JSON 序列化应为 [] 而不是 null）")
			}
		})
	}
}
