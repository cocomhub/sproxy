// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"testing"
	"time"
)

// TestTagReadCache_HitTTLAndInvalidate 锁定标签读缓存：命中返回副本、过期回落、
// owner/rel 精确失效与按 rel 跨 owner 失效（改名）。
func TestTagReadCache_HitTTLAndInvalidate(t *testing.T) {
	t.Parallel()
	s := &Service{}
	s.cacheTagRead("o", "a.txt", []string{"red"})
	got, ok := s.cachedTagRead("o", "a.txt")
	if !ok || len(got) != 1 || got[0] != "red" {
		t.Fatalf("命中失败：%v %v", got, ok)
	}
	got[0] = "mutated"
	if again, _ := s.cachedTagRead("o", "a.txt"); again[0] != "red" {
		t.Fatal("读缓存必须返回副本，调用方修改不得污染缓存")
	}
	s.invalidateTagRead("o", "a.txt")
	if _, ok := s.cachedTagRead("o", "a.txt"); ok {
		t.Fatal("精确失效后不得命中")
	}
	s.cacheTagRead("o1", "b.txt", []string{"x"})
	s.cacheTagRead("o2", "b.txt", []string{"y"})
	s.invalidateTagReadByRel("b.txt")
	if _, ok := s.cachedTagRead("o1", "b.txt"); ok {
		t.Fatal("按 rel 失效应覆盖所有 owner")
	}
	s.cacheTagRead("o", "old.txt", []string{"z"})
	s.tagCacheMu.Lock()
	e := s.tagCache[tagCacheKey("o", "old.txt")]
	e.at = time.Now().Add(-tagReadCacheTTL - time.Second)
	s.tagCache[tagCacheKey("o", "old.txt")] = e
	s.tagCacheMu.Unlock()
	if _, ok := s.cachedTagRead("o", "old.txt"); ok {
		t.Fatal("超过 TTL 必须回落")
	}
}
