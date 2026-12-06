// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"maps"
	"time"
)

// 外部卷 meta 读取（GET /api/files/meta）每次要读远端 meta blob：真机 p50 609ms，
// Web UI 反复打开同一文件的 meta 面板会重复付 RTT。这里做 **5s 短 TTL** 报告缓存：
// 写入（PUT /api/files/meta）成功即失效；跨进程变更最多滞后 5s（读展示可接受）。
const (
	externalMetaInfoTTL = 5 * time.Second
	externalMetaInfoCap = 512
)

type metaInfoCacheEntry struct {
	info MetaInfo
	at   time.Time
}

// cachedMetaInfo 命中未过期的外部卷 meta（返回深拷贝，避免调用方改到缓存）。
func (s *Service) cachedMetaInfo(key string) (MetaInfo, bool) {
	if s == nil {
		return MetaInfo{}, false
	}
	s.metaInfoMu.Lock()
	e, ok := s.metaInfoCache[key]
	s.metaInfoMu.Unlock()
	if !ok || time.Since(e.at) > externalMetaInfoTTL {
		return MetaInfo{}, false
	}
	return MetaInfo{Extra: maps.Clone(e.info.Extra), MTime: e.info.MTime, CTime: e.info.CTime}, true
}

func (s *Service) putMetaInfo(key string, info MetaInfo) {
	if s == nil {
		return
	}
	s.metaInfoMu.Lock()
	if s.metaInfoCache == nil {
		s.metaInfoCache = make(map[string]metaInfoCacheEntry)
	}
	if len(s.metaInfoCache) >= externalMetaInfoCap {
		// 简单上限：先清过期项，仍满则整体清空（缓存只是加速层，清空零正确性影响）。
		now := time.Now()
		for k, e := range s.metaInfoCache {
			if now.Sub(e.at) > externalMetaInfoTTL {
				delete(s.metaInfoCache, k)
			}
		}
		if len(s.metaInfoCache) >= externalMetaInfoCap {
			clear(s.metaInfoCache)
		}
	}
	s.metaInfoCache[key] = metaInfoCacheEntry{info: MetaInfo{Extra: maps.Clone(info.Extra), MTime: info.MTime, CTime: info.CTime}, at: time.Now()}
	s.metaInfoMu.Unlock()
}

// invalidateMetaInfo 在 meta 写入成功后失效对应条目（同进程立即可见）。
func (s *Service) invalidateMetaInfo(owner, remotePath string) {
	if s == nil {
		return
	}
	s.metaInfoMu.Lock()
	delete(s.metaInfoCache, metaInfoCacheKey(owner, remotePath))
	s.metaInfoMu.Unlock()
}

func metaInfoCacheKey(owner, remotePath string) string { return owner + "\x00" + remotePath }
