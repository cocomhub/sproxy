// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import "time"

// 标签读取（GET /api/tags）在外部卷上要读远端 meta：真机 p50 ~470ms。短 TTL 报告缓存
// （5s）降低重复读；写/改/删/改名路径显式失效，保证同进程后续读取立即可见。
const (
	tagReadCacheTTL = 5 * time.Second
	tagReadCacheCap = 1024
)

type tagReadCacheEntry struct {
	tags []string
	at   time.Time
}

// cacheTagRead 缓存一次标签读取结果（深拷贝，调用方不可改缓存）。
func (s *Service) cacheTagRead(owner, rel string, tags []string) {
	if s == nil {
		return
	}
	s.tagCacheMu.Lock()
	if s.tagCache == nil {
		s.tagCache = make(map[string]tagReadCacheEntry)
	}
	if len(s.tagCache) >= tagReadCacheCap {
		now := time.Now()
		for k, e := range s.tagCache {
			if now.Sub(e.at) > tagReadCacheTTL {
				delete(s.tagCache, k)
			}
		}
		if len(s.tagCache) >= tagReadCacheCap {
			clear(s.tagCache)
		}
	}
	cp := make([]string, len(tags))
	copy(cp, tags)
	s.tagCache[tagCacheKey(owner, rel)] = tagReadCacheEntry{tags: cp, at: time.Now()}
	s.tagCacheMu.Unlock()
}

func (s *Service) cachedTagRead(owner, rel string) ([]string, bool) {
	if s == nil {
		return nil, false
	}
	s.tagCacheMu.Lock()
	e, ok := s.tagCache[tagCacheKey(owner, rel)]
	s.tagCacheMu.Unlock()
	if !ok || time.Since(e.at) > tagReadCacheTTL {
		return nil, false
	}
	out := make([]string, len(e.tags))
	copy(out, e.tags)
	return out, true
}

// invalidateTagRead 失效某 owner+rel 的缓存（写/删标签后调用）。
func (s *Service) invalidateTagRead(owner, rel string) {
	if s == nil {
		return
	}
	s.tagCacheMu.Lock()
	delete(s.tagCache, tagCacheKey(owner, rel))
	s.tagCacheMu.Unlock()
}

// invalidateTagReadByRel 失效**所有 owner** 下该 rel 的缓存（改名迁移标签时调用）。
func (s *Service) invalidateTagReadByRel(rel string) {
	if s == nil {
		return
	}
	suffix := "\x00" + rel
	s.tagCacheMu.Lock()
	for k := range s.tagCache {
		if len(k) >= len(suffix) && k[len(k)-len(suffix):] == suffix {
			delete(s.tagCache, k)
		}
	}
	s.tagCacheMu.Unlock()
}

func tagCacheKey(owner, rel string) string { return owner + "\x00" + rel }
