// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import "testing"

// TestWindowBlobCache_BudgetDefaultsAndNil 锁定窗口密文缓存的构造契约：
//   - budget==0 ⇒ 使用默认 256MiB；
//   - budget<0 ⇒ 返回 nil（缓存关闭）。
//
// nil 契约：`windowBlobCache` 是纯嵌入、无包装方法，返回 nil 时**调用方须先判空**
// 再调用提升方法（与 blockletCache/metaEntryCache 一致）。本用例只锁定构造语义，
// 不为 nil 写调用包装。
func TestWindowBlobCache_BudgetDefaultsAndNil(t *testing.T) {
	t.Parallel()
	if c := newWindowBlobCache(-1); c != nil {
		t.Fatalf("budget<0 应返回 nil（缓存关闭），得到 %+v", c)
	}
	c := newWindowBlobCache(0)
	if c == nil {
		t.Fatal("budget==0 应使用默认预算")
	}
	if got := c.Budget(); got != defaultWindowBlobCacheBytes {
		t.Fatalf("默认预算应为 %d，得到 %d", int64(defaultWindowBlobCacheBytes), got)
	}
	explicit := newWindowBlobCache(1 << 20)
	if explicit == nil {
		t.Fatal("显式正预算不应关闭缓存")
	}
	if got := explicit.Budget(); got != 1<<20 {
		t.Fatalf("显式预算应为 %d，得到 %d", int64(1<<20), got)
	}
}
