// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// cachedfs_sizes.go 是区间读的**远端大小短 TTL 缓存**（P2-1）。
//
// 背景：I1 之后，满窗部分条目命中不再能自证文件当前大小（条目只证明下界），每次
// `OpenRangeRead` 都要确认一次远端大小。1 GB 顺序读按 4 MiB 窗口会打 256 次 Stat，
// 在网盘后端上每次几十~几百 ms ⇒ 明显的请求放大。
//
// 折中：按路径缓存**成功**的大小探测结果，TTL 1~5s（默认 2s）+ 条目数上限；写/删/改名/
// 显式失效都精确清掉对应前缀的缓存，因此「本层可见的变更」不会被陈旧大小误导。带外变更
// （本进程不知情的远端截短/替换）最坏在 TTL 内被读旧大小——与缓存本身的 `ttl_verify`
// 收敛域一致；越界判断仍以缓存条目窗口 + 远端大小双证据为准。
package cache

import (
	"strings"
	"sync"
	"time"
)

// defaultSizeCacheTTL 是远端大小探测结果的默认缓存时长。
//
// 取值折中：过短起不到合并连续窗口读的作用；过长会让带外变更在更久内不可见。
// 2s 足以覆盖一次顺序读（数百次窗口读）而远小于 `ttl_verify` 周期。
const defaultSizeCacheTTL = 2 * time.Second

// sizeCacheMaxEntries 是大小缓存的条目数上限：超过即整体清空重建（最坏代价是一轮
// 额外 Stat），避免长期运行后 map 无界增长。
const sizeCacheMaxEntries = 8192

// sizeEntry 是一条大小探测结果。
type sizeEntry struct {
	size      int64
	expiresAt time.Time
}

// sizeCache 是「路径 → 远端大小」的短 TTL 缓存（并发安全）。
type sizeCache struct {
	mu    sync.Mutex
	ttl   time.Duration
	items map[string]sizeEntry
	// now 可注入时钟（测试用；生产为 time.Now）。
	now func() time.Time
}

func newSizeCache(ttl time.Duration) *sizeCache {
	if ttl < 0 {
		// 显式关闭：不给 get 机会命中任何条目（put 仍写入但 TTL<=0 立即过期）。
		return &sizeCache{ttl: 0, items: make(map[string]sizeEntry), now: time.Now}
	}
	if ttl == 0 {
		ttl = defaultSizeCacheTTL
	}
	return &sizeCache{ttl: ttl, items: make(map[string]sizeEntry), now: time.Now}
}

// disabled 报告缓存是否被显式关闭（SizeCacheTTL<0）。
func (s *sizeCache) disabled() bool { return s == nil || s.ttl <= 0 }

// get 返回未过期的大小；未命中/已过期返回 false（过期项顺带删除）。
func (s *sizeCache) get(p string) (int64, bool) {
	if s.disabled() {
		return 0, false
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	it, ok := s.items[p]
	if !ok {
		return 0, false
	}
	if !now.Before(it.expiresAt) {
		delete(s.items, p)
		return 0, false
	}
	return it.size, true
}

// put 记录一次成功的大小探测。
func (s *sizeCache) put(p string, size int64) {
	if s.disabled() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.items) >= sizeCacheMaxEntries {
		s.items = make(map[string]sizeEntry, sizeCacheMaxEntries)
	}
	s.items[p] = sizeEntry{size: size, expiresAt: s.now().Add(s.ttl)}
}

// invalidatePrefix 清掉命中路径段边界前缀的缓存（与失效语义同源：`a` 命中 `a` 与 `a/b`，
// 不误伤 `ab`）。
func (s *sizeCache) invalidatePrefix(prefix string) {
	if s == nil {
		return
	}
	prefix = strings.Trim(prefix, "/")
	s.mu.Lock()
	defer s.mu.Unlock()
	for p := range s.items {
		if PathHasPrefix(p, prefix) {
			delete(s.items, p)
		}
	}
}

// invalidatePath 精确清掉单条路径的缓存（对象级失效/写穿成功后使用）。
func (s *sizeCache) invalidatePath(p string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.items, strings.Trim(p, "/"))
}

// len 返回当前缓存条目数（测试观测用）。
func (s *sizeCache) len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.items)
}
