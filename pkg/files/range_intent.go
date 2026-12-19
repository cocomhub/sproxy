// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// range_intent.go 把 HTTP `/download` 的单区间 Range 头转成请求级 RangeIntent：
//   - 显式单区间（bytes=start-end）带长度，可被顺序访问追踪器观察；
//   - 相邻连续请求达到阈值后提升 PromoteCache（允许外部源/缓存窗口回填）；
//   - 孤立小范围请求保持 PromoteCache=false，交给外部源归一化为 ExactRead；
//   - 多区间、If-Range、transform、非 GET、本地卷（Source==nil）一律不注入意图。
package files

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/internal/httpx"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

const (
	// rangeSequenceTTL 是相邻顺序访问的有效窗口；超过此时长的第二段不提升（按孤立读）。
	rangeSequenceTTL = 30 * time.Second
	// rangeSequenceMaxEntries 限制追踪器条目上限（有界内存，避免长期运行累积文件键）。
	rangeSequenceMaxEntries = 512
	// rangeSequencePromoteAfter 是提升为顺序缓存所需的最少连续相邻请求数（第 2 段即提升）。
	rangeSequencePromoteAfter = 2
)

type rangeSequenceEntry struct {
	end   int64
	at    time.Time
	count int
}

// rangeSequenceTracker 记录每个文件的最近一次单区间结束位置，识别相邻顺序小请求。
// 仅服务当前进程内 `/download` 优化决策，不持久化、不影响正确性；零值可用。
type rangeSequenceTracker struct {
	mu      sync.Mutex
	entries map[string]rangeSequenceEntry
}

// observe 记录一次单区间访问并返回本次是否应允许缓存回填（连续相邻达到阈值）。
func (t *rangeSequenceTracker) observe(key string, start, end int64, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.entries == nil {
		t.entries = make(map[string]rangeSequenceEntry)
	}
	count := 1
	if prev, ok := t.entries[key]; ok && prev.end == start && now.Sub(prev.at) >= 0 && now.Sub(prev.at) <= rangeSequenceTTL {
		count = prev.count + 1
		if count > rangeSequencePromoteAfter {
			count = rangeSequencePromoteAfter
		}
	}
	t.entries[key] = rangeSequenceEntry{end: end, at: now, count: count}
	if len(t.entries) > rangeSequenceMaxEntries {
		t.pruneLocked(now)
	}
	return count >= rangeSequencePromoteAfter
}

// pruneLocked 先清过期条目，仍超限时逐出最旧条目（上限有界，避免 map 无界增长）。
func (t *rangeSequenceTracker) pruneLocked(now time.Time) {
	for k, v := range t.entries {
		if now.Sub(v.at) > rangeSequenceTTL {
			delete(t.entries, k)
		}
	}
	for len(t.entries) > rangeSequenceMaxEntries {
		var oldestKey string
		var oldest time.Time
		first := true
		for k, v := range t.entries {
			if first || v.at.Before(oldest) {
				oldestKey, oldest, first = k, v.at, false
			}
		}
		if first {
			break
		}
		delete(t.entries, oldestKey)
	}
}

// downloadRangeContext 为外部卷 `/download` 的单区间请求注入 RangeIntent（失败/不支持
// 场景返回原请求 ctx，零行为变化）。
func downloadRangeContext(r *http.Request, dp DownloadPath, owner string, tracker *rangeSequenceTracker, now time.Time) context.Context {
	ctx := r.Context()
	if r.Method != http.MethodGet || dp.Source == nil || r.Header.Get("If-Range") != "" || r.URL.Query().Get("transform") != "" {
		return ctx
	}
	span, ok := httpx.ParseSingleRangeHeader(r.Header.Get("Range"))
	if !ok {
		return ctx
	}
	intent := syncpkg.RangeIntent{Offset: span.Start, Length: span.Length}
	if span.Start >= 0 && span.Length > 0 {
		key := owner + "\x00" + dp.VolumeName + "\x00" + dp.Rel
		intent.PromoteCache = tracker.observe(key, span.Start, span.Start+span.Length, now)
	}
	return syncpkg.WithRangeIntent(ctx, intent)
}

// downloadRangeContextForRequest 是 Download 的实例入口（注入本 Service 的顺序追踪器）。
func (s *Service) downloadRangeContextForRequest(r *http.Request, dp DownloadPath) context.Context {
	return downloadRangeContext(r, dp, normalizeOwner(s.rt.actorOf(r)), &s.rangeSeq, time.Now())
}
