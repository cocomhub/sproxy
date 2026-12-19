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
	"strings"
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
	// rangeSequenceMaxTracks 限制每个文件保留的并发顺序流（交错读者互不覆盖）。
	rangeSequenceMaxTracks = 4
	// rangeSequencePromoteAfter 是提升为顺序缓存所需的最少连续相邻请求数（第 2 段）。
	rangeSequencePromoteAfter = 2
	// rangeSequencePromoteMinBytes 是提升所需的最小连续累计字节：避免 64KiB 等极小相邻两段
	// 立刻触发 4–8MiB 缓存回填造成共享池污染；256KiB 两段（512KiB）即达到提升门槛。
	rangeSequencePromoteMinBytes = 512 << 10
)

// rangeSequenceTrack 是一条连续顺序访问流：start 固定为首段起点，end 随相邻段推进；
// count 封顶在提升阈值（防止计数溢出/无意义增长）。
type rangeSequenceTrack struct {
	start int64
	end   int64
	count int
	at    time.Time
}

// rangeSequenceEntry 是单个文件键下的最近并发顺序流集合（有界条数）。
type rangeSequenceEntry struct {
	tracks []rangeSequenceTrack
	at     time.Time
}

// rangeSequenceTracker 记录每个文件的最近顺序访问流，识别相邻顺序小请求。
// 仅服务当前进程内 `/download` 优化决策，不持久化、不影响正确性；零值可用。
type rangeSequenceTracker struct {
	mu      sync.Mutex
	entries map[string]rangeSequenceEntry
}

func freshRangeAt(at, now time.Time) bool {
	dt := now.Sub(at)
	return dt >= 0 && dt <= rangeSequenceTTL
}

// observe 记录一次单区间访问并返回本次是否应允许缓存回填：
// 仅当本次与某条新鲜顺序流相邻，且该流连续请求数 ≥2、累计跨度 ≥512KiB 时提升。
func (t *rangeSequenceTracker) observe(key string, start, end int64, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.entries == nil {
		t.entries = make(map[string]rangeSequenceEntry)
	}
	entry := t.entries[key]
	promoted := false
	matched := false
	for i := range entry.tracks {
		tr := &entry.tracks[i]
		if tr.end != start || !freshRangeAt(tr.at, now) {
			continue
		}
		tr.end = end
		tr.count = min(tr.count+1, rangeSequencePromoteAfter)
		tr.at = now
		promoted = tr.count >= rangeSequencePromoteAfter && end-tr.start >= rangeSequencePromoteMinBytes
		matched = true
		break
	}
	if !matched {
		entry.tracks = append(entry.tracks, rangeSequenceTrack{start: start, end: end, count: 1, at: now})
	}
	entry.tracks = pruneRangeTracks(entry.tracks, now)
	entry.at = now
	t.entries[key] = entry
	if len(t.entries) > rangeSequenceMaxEntries {
		t.pruneLocked(now)
	}
	return promoted
}

// pruneRangeTracks 清理过期轨道并保留最新 rangeSequenceMaxTracks 条（默认路径仅过期清理）。
func pruneRangeTracks(tracks []rangeSequenceTrack, now time.Time) []rangeSequenceTrack {
	out := tracks[:0]
	for _, tr := range tracks {
		if freshRangeAt(tr.at, now) {
			out = append(out, tr)
		}
	}
	for len(out) > rangeSequenceMaxTracks {
		oldest := 0
		for i := 1; i < len(out); i++ {
			if out[i].at.Before(out[oldest].at) {
				oldest = i
			}
		}
		out = append(out[:oldest], out[oldest+1:]...)
	}
	return out
}

// pruneLocked 先清过期文件条目，仍超限时逐出最旧条目（上限有界，避免 map 无界增长）。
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

// rangeIntentMetrics 是可选计量能力：装配层 *metrics.Metrics 实现；测试/旧替身无需实现（类型断言）。
type rangeIntentMetrics interface {
	RecordRangeIntent(endpoint, mode string, bytes int64)
	RecordRangeIntentSkipped(endpoint, reason string)
}

const (
	rangeSkipNonGet           = "non_get"
	rangeSkipLocalVolume      = "local_volume"
	rangeSkipNoSource         = "no_source"
	rangeSkipIfRange          = "if_range"
	rangeSkipTransform        = "transform"
	rangeSkipUnsupportedRange = "unsupported_range"
	rangeSkipInvalidRange     = "invalid_range"
)

type rangeIntentDecision struct {
	mode   string // exact/promote/normal/unknown；空 = 未注入（非 Range 或 skip）
	skip   string // 非空 = 未注入并记录跳过原因
	length int64
}

func rangeSequenceKey(owner string, dp DownloadPath) string {
	return owner + "\x00" + dp.VolumeName + "\x00" + dp.Rel
}

// rangeIntentMode 按文件层已知信息归类最终 intent 模式（与 external source 归一化阈值同源：
// /download ≤4MiB 精确；/download/chunk <4MiB 精确，4MiB 默认整块保持正常缓存）。
func rangeIntentMode(promote bool, length int64, chunkEndpoint bool) string {
	if promote {
		return syncpkg.RangeIntentModePromote
	}
	if length <= 0 {
		return syncpkg.RangeIntentModeUnknown
	}
	limit := syncpkg.RangeExactMaxBytes
	if chunkEndpoint {
		limit--
	}
	if length <= limit {
		return syncpkg.RangeIntentModeExact
	}
	return syncpkg.RangeIntentModeNormal
}

// buildDownloadRangeContext 为外部卷 `/download` 构造 RangeIntent 及决策元数据。
func buildDownloadRangeContext(r *http.Request, dp DownloadPath, owner string, tracker *rangeSequenceTracker, now time.Time) (context.Context, rangeIntentDecision) {
	ctx := r.Context()
	rangeHeader := strings.TrimSpace(r.Header.Get("Range"))
	if rangeHeader == "" {
		return ctx, rangeIntentDecision{} // 非 Range 请求不计 intent 指标
	}
	if r.Method != http.MethodGet {
		return ctx, rangeIntentDecision{skip: rangeSkipNonGet}
	}
	if dp.Source == nil {
		return ctx, rangeIntentDecision{skip: rangeSkipLocalVolume}
	}
	if r.Header.Get("If-Range") != "" {
		return ctx, rangeIntentDecision{skip: rangeSkipIfRange}
	}
	if r.URL.Query().Get("transform") != "" {
		return ctx, rangeIntentDecision{skip: rangeSkipTransform}
	}
	span, ok := httpx.ParseSingleRangeHeader(rangeHeader)
	if !ok {
		return ctx, rangeIntentDecision{skip: rangeSkipUnsupportedRange}
	}
	intent := syncpkg.RangeIntent{Offset: span.Start, Length: span.Length}
	if span.Start >= 0 && span.Length > 0 {
		intent.PromoteCache = tracker.observe(rangeSequenceKey(owner, dp), span.Start, span.Start+span.Length, now)
	}
	return syncpkg.WithRangeIntent(ctx, intent), rangeIntentDecision{
		mode:   rangeIntentMode(intent.PromoteCache, span.Length, false),
		length: span.Length,
	}
}

// downloadRangeContext 为外部卷 `/download` 的单区间请求注入 RangeIntent（失败/不支持
// 场景返回原请求 ctx，零行为变化；指标在 Request 入口记录）。
func downloadRangeContext(r *http.Request, dp DownloadPath, owner string, tracker *rangeSequenceTracker, now time.Time) context.Context {
	ctx, _ := buildDownloadRangeContext(r, dp, owner, tracker, now)
	return ctx
}

// downloadRangeContextForRequest 是 Download 的实例入口（注入本 Service 的顺序追踪器并记录指标）。
func (s *Service) downloadRangeContextForRequest(r *http.Request, dp DownloadPath) context.Context {
	owner := ""
	if s != nil && s.rt.actor != nil {
		owner = normalizeOwner(s.rt.actorOf(r))
	}
	ctx, decision := buildDownloadRangeContext(r, dp, owner, &s.rangeSeq, time.Now())
	s.recordRangeIntentResult(syncpkg.RangeIntentEndpointDownload, decision)
	return ctx
}

// buildChunkRangeContext 构建 `/download/chunk` 的 ctx（读取长度 + 相邻顺序提升意图）。
func buildChunkRangeContext(r *http.Request, dp DownloadPath, owner string, tracker *rangeSequenceTracker, offset, length int64, now time.Time) (context.Context, rangeIntentDecision) {
	ctx := WithChunkReadLength(r.Context(), length)
	if r.Method != http.MethodGet {
		return ctx, rangeIntentDecision{skip: rangeSkipNonGet}
	}
	if dp.Source == nil {
		return ctx, rangeIntentDecision{skip: rangeSkipNoSource}
	}
	if offset < 0 || length <= 0 {
		return ctx, rangeIntentDecision{skip: rangeSkipInvalidRange}
	}
	promote := tracker.observe(rangeSequenceKey(owner, dp), offset, offset+length, now)
	intent := syncpkg.RangeIntent{Offset: offset, Length: length, PromoteCache: promote}
	return syncpkg.WithRangeIntent(ctx, intent), rangeIntentDecision{
		mode:   rangeIntentMode(promote, length, true),
		length: length,
	}
}

// chunkRangeContext 为 `/download/chunk` 构造带读取长度的 ctx，并注入同样的请求级
// RangeIntent：相邻顺序小块可从第 2 段提升缓存；孤立 <4MiB 块保持 ExactRead 不放大。
func (s *Service) chunkRangeContext(r *http.Request, dp DownloadPath, offset, length int64) context.Context {
	owner := ""
	if s != nil && s.rt.actor != nil {
		owner = normalizeOwner(s.rt.actorOf(r))
	}
	ctx, decision := buildChunkRangeContext(r, dp, owner, &s.rangeSeq, offset, length, time.Now())
	s.recordRangeIntentResult(syncpkg.RangeIntentEndpointChunk, decision)
	return ctx
}

// chunkRangeContext 构建 `/download/chunk` 的 ctx（纯函数入口，测试/既有调用兼容）。
func chunkRangeContext(r *http.Request, dp DownloadPath, owner string, tracker *rangeSequenceTracker, offset, length int64, now time.Time) context.Context {
	ctx, _ := buildChunkRangeContext(r, dp, owner, tracker, offset, length, now)
	return ctx
}

func (s *Service) recordRangeIntentResult(endpoint string, decision rangeIntentDecision) {
	if decision.skip != "" {
		s.recordRangeIntentSkipped(endpoint, decision.skip)
		return
	}
	if decision.mode != "" {
		s.recordRangeIntent(endpoint, decision.mode, decision.length)
	}
}

func (s *Service) recordRangeIntent(endpoint, mode string, bytes int64) {
	if s == nil {
		return
	}
	mr := s.rt.metricsRecorder()
	if mr == nil {
		return
	}
	if m, ok := mr.(rangeIntentMetrics); ok {
		m.RecordRangeIntent(endpoint, mode, bytes)
	}
}

func (s *Service) recordRangeIntentSkipped(endpoint, reason string) {
	if s == nil {
		return
	}
	mr := s.rt.metricsRecorder()
	if mr == nil {
		return
	}
	if m, ok := mr.(rangeIntentMetrics); ok {
		m.RecordRangeIntentSkipped(endpoint, reason)
	}
}
