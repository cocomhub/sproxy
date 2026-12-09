// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

import "testing"

// TestSameEntrySnapshot_IgnoresVolatileAccess 锁定：读命中/核对推进的易变字段不能让删除
// 快照比较失败（否则 DeleteEntry 在并发访问下频繁误报“条目不存在”）；内容/身份变化仍须拒绝。
func TestSameEntrySnapshot_IgnoresVolatileAccess(t *testing.T) {
	t.Parallel()
	seen := Entry{Storage: 0, Size: 10, MTime: 2, AccessAt: 3, LocalHash: "abc", ETag: "etag", LastVerifyAt: 4, MissingRounds: 1, StaleRounds: 2}
	cur := seen
	cur.AccessAt++
	cur.LastVerifyAt++
	cur.MissingRounds++
	cur.StaleRounds++
	if !sameEntrySnapshot(cur, seen) {
		t.Fatal("仅 AccessAt/核对字段变化不应使快照失效")
	}
	cur.ETag = "other"
	if sameEntrySnapshot(cur, seen) {
		t.Fatal("ETag 变化必须使快照失效")
	}
}
