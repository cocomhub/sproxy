// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package audit

import (
	"sync"
	"time"
)

// ColdMetaCache 缓存冷段的首/末条目时间，避免每次审计查询对每个段重复做
// 「首 64 KiB + 尾 64 KiB」区间探测。冷段封段后不可变；以 (path,size,mtime) 作失效键，
// 任一变化即重新探测。仅缓存 mtime 已知（>0）的段。
//
// 有界：超过 max 直接整体重建（冷段数量通常远小于上限；避免引入 LRU 复杂度）。
type ColdMetaCache struct {
	mu      sync.Mutex
	max     int
	entries map[string]coldMeta
}

type coldMeta struct {
	size  int64
	mtime int64
	first time.Time
	last  time.Time
}

// NewColdMetaCache 创建缓存；max<=0 使用 8192。
func NewColdMetaCache(max int) *ColdMetaCache {
	if max <= 0 {
		max = 8192
	}
	return &ColdMetaCache{max: max, entries: make(map[string]coldMeta, max)}
}

func (c *ColdMetaCache) lookup(path string, size, mtime int64) (time.Time, time.Time, bool) {
	if c == nil || mtime <= 0 {
		return time.Time{}, time.Time{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[path]
	if !ok || e.size != size || e.mtime != mtime {
		return time.Time{}, time.Time{}, false
	}
	return e.first, e.last, true
}

func (c *ColdMetaCache) put(path string, size, mtime int64, first, last time.Time) {
	if c == nil || mtime <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil || len(c.entries) >= c.max {
		c.entries = make(map[string]coldMeta, c.max)
	}
	c.entries[path] = coldMeta{size: size, mtime: mtime, first: first, last: last}
}
