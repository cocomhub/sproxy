// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

// pool_util_prefix_test.go 锁定 `PathHasPrefix` 的**路径段边界**语义。
//
// 为什么必须锁（2026-12-04）：它是 `PurgePrefix` / `PrefixBytes` / `InvalidatePrefix` 的匹配谓词 ——
// 决定「清空/统计哪个范围」。若被「简化」成 `strings.HasPrefix`，`--path s/ab` 会连
// `s/abc/...` 一起删（**误删他人数据**），且编译器与现有测试都发现不了（此前完全没有测试）。

import (
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

func TestPathHasPrefix_SegmentBoundary(t *testing.T) {
	t.Parallel()
	cases := []struct {
		path, prefix string
		want         bool
	}{
		// 空前缀 = 全部命中（整卷/整池清空的实现基础）。
		{"s/ab/x", "", true},
		{"", "", true},
		// 精确相等。
		{"s/ab", "s/ab", true},
		// 子路径命中。
		{"s/ab/x", "s/ab", true},
		{"s/ab/x/y", "s/ab", true},
		// **同前缀不同目录不得命中**（这是误删边界）。
		{"s/abc/x", "s/ab", false},
		{"s/abc", "s/ab", false},
		{"s/ab-x/y", "s/ab", false},
		// 父目录不匹配子前缀。
		{"s/ab", "s/ab/x", false},
		// 完全不相关。
		{"t/ab/x", "s/ab", false},
	}
	for _, c := range cases {
		if got := cache.PathHasPrefix(c.path, c.prefix); got != c.want {
			t.Fatalf("cache.PathHasPrefix(%q, %q) = %v，want %v", c.path, c.prefix, got, c.want)
		}
	}
}

// TestPurgePrefix_DoesNotCrossSegmentBoundary 是**端到端**锁定：真实池里 purge 一个前缀，
// 不得带走「同字符串前缀的邻近目录」。
func TestPurgePrefix_DoesNotCrossSegmentBoundary(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	for _, rel := range []string{"s/ab/x", "s/ab/y", "s/abc/z", "s/ab-other/w", "t/ab/v"} {
		writeEntry(t, p, cache.EntryRef{Owner: "v", Volume: "v", Path: "v/" + rel}, "data")
	}
	if n := len(p.Entries()); n != 5 {
		t.Fatalf("夹具条目 = %d，want 5", n)
	}
	removed, _, pending, err := p.PurgePrefix("v", "v/s/ab", false)
	if err != nil {
		t.Fatalf("PurgePrefix: %v", err)
	}
	if removed != 2 || pending != 0 {
		t.Fatalf("removed = %d（want 2：s/ab/x + s/ab/y），pending = %d", removed, pending)
	}
	left := map[string]bool{}
	for _, e := range p.Entries() {
		left[e.Path] = true
	}
	for _, must := range []string{"v/s/abc/z", "v/s/ab-other/w", "v/t/ab/v"} {
		if !left[must] {
			t.Fatalf("不得误删 %q（同字符串前缀的邻近路径）；剩余=%v", must, left)
		}
	}
}
