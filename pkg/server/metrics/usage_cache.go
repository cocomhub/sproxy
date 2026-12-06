// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package metrics

import (
	"sync"
	"time"
)

// UsageCache 是「卷用量报告值」的短时 TTL 缓存（按卷名），支持 stale-while-revalidate：
// 过期但未超 maxStale 时**立即返回旧值**，由调用方触发一次后台刷新（单飞）。
//
// 为什么需要：某些后端（vaultlocal 的 Ledger 账本）计算一次用量要扫描全部分片；真机实测
// 单次 3.9 s ⇒ 面板每 15 s 抓一次、API 每次轮询都持续烧 CPU 且请求要等 3.9 s。
//
// 只缓存**报告值**：配额强制路径（`Counter.Used()` / `Ledger.Total()`）保持实时，不受影响。
// 零值可用；nil 安全；并发安全。
type UsageCache struct {
	mu         sync.Mutex
	entries    map[string]UsageEntry
	refreshing map[string]bool
}

// UsageEntry 是一次用量采样。
type UsageEntry struct {
	Usage int64
	Known bool
	At    time.Time
}

// Get 返回 TTL 内的缓存值；ttl<=0 视为不缓存。
func (c *UsageCache) Get(name string, ttl time.Duration) (usage int64, known, ok bool) {
	if c == nil {
		return 0, false, false
	}
	c.mu.Lock()
	e, hit := c.entries[name]
	c.mu.Unlock()
	if !hit || ttl <= 0 || time.Since(e.At) > ttl {
		return 0, false, false
	}
	return e.Usage, e.Known, true
}

// Read 返回缓存值及其新鲜度：
//   - fresh=true：age ≤ ttl，可直接使用；
//   - fresh=false && stale=true：ttl < age ≤ maxStale，可先返回旧值并触发后台刷新；
//   - 两者皆 false：无可用值（未写入或超过 maxStale）。
func (c *UsageCache) Read(name string, ttl, maxStale time.Duration) (usage int64, known, fresh, stale bool) {
	if c == nil {
		return 0, false, false, false
	}
	c.mu.Lock()
	e, hit := c.entries[name]
	c.mu.Unlock()
	if !hit {
		return 0, false, false, false
	}
	age := time.Since(e.At)
	switch {
	case ttl > 0 && age <= ttl:
		return e.Usage, e.Known, true, false
	case maxStale > 0 && age <= maxStale:
		return e.Usage, e.Known, false, true
	default:
		return 0, false, false, false
	}
}

// TryBeginRefresh 取得某卷的后台刷新权（单飞）：已有刷新在跑 ⇒ false。
func (c *UsageCache) TryBeginRefresh(name string) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.refreshing[name] {
		return false
	}
	if c.refreshing == nil {
		c.refreshing = make(map[string]bool)
	}
	c.refreshing[name] = true
	return true
}

// EndRefresh 释放刷新权（必须与成功的 TryBeginRefresh 成对调用，defer 最稳）。
func (c *UsageCache) EndRefresh(name string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	delete(c.refreshing, name)
	c.mu.Unlock()
}

// Put 记录一次采样（同时清除该卷的刷新中标记）。
func (c *UsageCache) Put(name string, usage int64, known bool) {
	c.PutAt(name, usage, known, time.Now())
}

// PutAt 记录带显式时间的采样（测试/回填用；生产用 Put）。
func (c *UsageCache) PutAt(name string, usage int64, known bool, at time.Time) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.entries == nil {
		c.entries = make(map[string]UsageEntry)
	}
	c.entries[name] = UsageEntry{Usage: usage, Known: known, At: at}
	delete(c.refreshing, name)
	c.mu.Unlock()
}
