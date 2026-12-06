// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package metrics

import (
	"testing"
	"time"
)

// TestUsageCache_ReadStates 锁定三态：fresh / stale（可旧值 + 后台刷新）/ miss。
func TestUsageCache_ReadStates(t *testing.T) {
	t.Parallel()
	var c UsageCache
	now := time.Now()
	c.PutAt("fresh", 100, true, now)
	c.PutAt("stale", 0, false, now.Add(-5*time.Second))

	if u, known, fresh, stale := c.Read("fresh", time.Minute, 4*time.Minute); !fresh || stale || u != 100 || !known {
		t.Fatalf("fresh: got (%d,%v,%v,%v)", u, known, fresh, stale)
	}
	if u, known, fresh, stale := c.Read("stale", 2*time.Second, 4*time.Minute); fresh || !stale || u != 0 || known {
		t.Fatalf("stale: got (%d,%v,%v,%v)", u, known, fresh, stale)
	}
	if _, _, fresh, stale := c.Read("missing", time.Minute, time.Minute); fresh || stale {
		t.Fatal("未写入的键必须是 miss")
	}
	c.PutAt("old", 1, true, now.Add(-time.Hour))
	if _, _, fresh, stale := c.Read("old", time.Second, time.Minute); fresh || stale {
		t.Fatal("超过 maxStale 必须是 miss（不得无限使用旧值）")
	}
}

// TestUsageCache_RefreshSingleFlight 锁定后台刷新单飞：并发 TryBeginRefresh 只成功一次。
func TestUsageCache_RefreshSingleFlight(t *testing.T) {
	t.Parallel()
	var c UsageCache
	if !c.TryBeginRefresh("v") {
		t.Fatal("首次刷新应取得权限")
	}
	if c.TryBeginRefresh("v") {
		t.Fatal("刷新进行中不得再次取得权限")
	}
	c.EndRefresh("v")
	if !c.TryBeginRefresh("v") {
		t.Fatal("EndRefresh 后应可再次取得权限")
	}
}
