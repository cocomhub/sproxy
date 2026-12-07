// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"errors"
	"maps"
	"net/http"
	"time"
)

// 外部卷 meta 读取（GET /api/files/meta）每次要读远端 meta blob：真机 p50 609ms，
// Web UI 反复打开同一文件的 meta 面板会重复付 RTT。这里做 **5s 短 TTL** 报告缓存：
// 写入（PUT /api/files/meta）成功即失效；跨进程变更最多滞后 5s（读展示可接受）。
const (
	externalMetaInfoTTL = 5 * time.Second
	// externalMetaMissTTL 是 404 负缓存：外部卷「文件不存在」需扫全部卷（N×RTT），
	// 反复探测同一缺失路径（UI/CLI 重试）无需重复扫描。2s 足够短，上传后立即可见。
	externalMetaMissTTL = 2 * time.Second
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
	delete(s.metaInfoMiss, key)
	s.metaInfoMu.Unlock()
}

// invalidateMetaInfo 在 meta 写入成功后失效对应条目（同进程立即可见）。
func (s *Service) invalidateMetaInfo(owner, remotePath string) {
	if s == nil {
		return
	}
	key := metaInfoCacheKey(owner, remotePath)
	s.metaInfoMu.Lock()
	delete(s.metaInfoCache, key)
	delete(s.metaInfoMiss, key)
	s.metaInfoMu.Unlock()
}

// cachedMetaMiss 返回 2s 内缓存的 404（避免反复扫描全部外部卷）。
func (s *Service) cachedMetaMiss(key string) (error, bool) {
	if s == nil {
		return nil, false
	}
	s.metaInfoMu.Lock()
	e, ok := s.metaInfoMiss[key]
	s.metaInfoMu.Unlock()
	if !ok || time.Since(e.at) > externalMetaMissTTL {
		return nil, false
	}
	return e.err, true
}

// putMetaMiss 缓存一次「文件不存在」结果（仅 404；其它错误不缓存）。
func (s *Service) putMetaMiss(key string, err error) {
	var he *HTTPError
	if !errors.As(err, &he) || he.Status != http.StatusNotFound {
		return
	}
	s.metaInfoMu.Lock()
	if s.metaInfoMiss == nil {
		s.metaInfoMiss = make(map[string]metaMissEntry)
	}
	if len(s.metaInfoMiss) >= externalMetaInfoCap {
		now := time.Now()
		for k, e := range s.metaInfoMiss {
			if now.Sub(e.at) > externalMetaMissTTL {
				delete(s.metaInfoMiss, k)
			}
		}
	}
	s.metaInfoMiss[key] = metaMissEntry{err: err, at: time.Now()}
	s.metaInfoMu.Unlock()
}

type metaMissEntry struct {
	err error
	at  time.Time
}

func metaInfoCacheKey(owner, remotePath string) string { return owner + "\x00" + remotePath }
