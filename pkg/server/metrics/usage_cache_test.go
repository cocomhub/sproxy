// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package metrics

import (
	"testing"
	"time"
)

// TestUsageCache_HitTTLAndIsolation 锁定报告缓存语义：TTL 内命中、过期回落、键隔离；
// 未知（Known=false）也缓存（避免反复扫描账本）。
func TestUsageCache_HitTTLAndIsolation(t *testing.T) {
	t.Parallel()
	var c UsageCache
	c.Put("a", 100, true)
	c.Put("b", 0, false)

	if u, known, ok := c.Get("a", time.Minute); !ok || u != 100 || !known {
		t.Fatalf("TTL 内应命中 (100,true)，got (%d,%v,%v)", u, known, ok)
	}
	if u, known, ok := c.Get("b", time.Minute); !ok || u != 0 || known {
		t.Fatalf("未知用量也应缓存 (0,false)，got (%d,%v,%v)", u, known, ok)
	}
	if _, _, ok := c.Get("missing", time.Minute); ok {
		t.Fatal("未写入的键不得命中")
	}
	c.entries["a"] = UsageEntry{Usage: 7, Known: true, At: time.Now().Add(-time.Hour)}
	if _, _, ok := c.Get("a", time.Minute); ok {
		t.Fatal("超过 TTL 必须回落（不得返回陈旧值）")
	}
}
