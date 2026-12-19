// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

type stubDownloadSource struct{}

func (stubDownloadSource) Stat(context.Context) (fs.FileInfo, error) {
	return nil, errors.New("stub")
}

func (stubDownloadSource) Open(context.Context) (SeekReadCloser, error) {
	return nil, errors.New("stub")
}

func TestRangeSequenceTracker_PromoteSequential(t *testing.T) {
	t.Parallel()
	tr := &rangeSequenceTracker{}
	now := time.Unix(1000, 0)
	const step = int64(256 << 10)
	if tr.observe("k", 0, step, now) {
		t.Fatal("首个区间不得直接 promote")
	}
	if !tr.observe("k", step, 2*step, now.Add(time.Second)) {
		t.Fatal("相邻第二段（累计 512KiB）应 promote")
	}
	if !tr.observe("k", 2*step, 3*step, now.Add(2*time.Second)) {
		t.Fatal("连续相邻第三段应持续 promote")
	}
	jump := int64(5 << 20)
	if tr.observe("k", jump, jump+step, now.Add(3*time.Second)) {
		t.Fatal("非相邻跳转应重置（不 promote）")
	}
	if !tr.observe("k", jump+step, jump+2*step, now.Add(4*time.Second)) {
		t.Fatal("跳转后的相邻段应重新 promote")
	}
	if tr.observe("k", jump+2*step, jump+3*step, now.Add(4*time.Second+rangeSequenceTTL+time.Second)) {
		t.Fatal("TTL 过期后的相邻段应重置（不 promote）")
	}
	if tr.observe("other", step, 2*step, now.Add(5*time.Second)) {
		t.Fatal("不同 key 不应互相 promote")
	}
}

func TestRangeSequenceTracker_SmallAdjacentNeedsCumulativeSpan(t *testing.T) {
	t.Parallel()
	tr := &rangeSequenceTracker{}
	now := time.Unix(1100, 0)
	const step = int64(64 << 10)
	for i := range 9 {
		promote := tr.observe("k", int64(i)*step, int64(i+1)*step, now.Add(time.Duration(i)*time.Second))
		if i < 7 && promote {
			t.Fatalf("第 %d 段累计 %d 字节 <512KiB 不得 promote", i+1, int64(i+1)*step)
		}
		if i >= 7 && !promote {
			t.Fatalf("第 %d 段累计 %d 字节应 promote", i+1, int64(i+1)*step)
		}
	}
}

func TestRangeSequenceTracker_InterleavedStreams(t *testing.T) {
	t.Parallel()
	tr := &rangeSequenceTracker{}
	now := time.Unix(1200, 0)
	const step = int64(256 << 10)
	a, b := int64(0), int64(8<<20)
	if tr.observe("k", a, a+step, now) {
		t.Fatal("流 A 首段不得 promote")
	}
	if tr.observe("k", b, b+step, now.Add(time.Second)) {
		t.Fatal("流 B 首段不得 promote")
	}
	if !tr.observe("k", a+step, a+2*step, now.Add(2*time.Second)) {
		t.Fatal("交错后流 A 第二段应 promote（不得被 B 覆盖重置）")
	}
	if !tr.observe("k", b+step, b+2*step, now.Add(3*time.Second)) {
		t.Fatal("交错后流 B 第二段应 promote（不得被 A 覆盖重置）")
	}
}

func TestRangeSequenceTracker_TracksBounded(t *testing.T) {
	t.Parallel()
	tr := &rangeSequenceTracker{}
	now := time.Unix(1300, 0)
	for i := range rangeSequenceMaxTracks + 3 {
		start := int64(i) << 30
		tr.observe("k", start, start+1, now.Add(time.Duration(i)*time.Second))
	}
	tr.mu.Lock()
	n := len(tr.entries["k"].tracks)
	tr.mu.Unlock()
	if n > rangeSequenceMaxTracks {
		t.Fatalf("每文件轨道上限失守: %d > %d", n, rangeSequenceMaxTracks)
	}
}

func TestRangeSequenceTracker_BoundedEntries(t *testing.T) {
	t.Parallel()
	tr := &rangeSequenceTracker{}
	now := time.Unix(2000, 0)
	for i := range rangeSequenceMaxEntries + 100 {
		tr.observe("k"+string(rune('a'+i%26))+"-"+time.Duration(i).String(), 0, 1, now.Add(time.Duration(i)*time.Millisecond))
	}
	tr.mu.Lock()
	n := len(tr.entries)
	tr.mu.Unlock()
	if n > rangeSequenceMaxEntries {
		t.Fatalf("tracker 条目上限失守: %d > %d", n, rangeSequenceMaxEntries)
	}
}

func TestChunkRangeContext(t *testing.T) {
	t.Parallel()
	tr := &rangeSequenceTracker{}
	now := time.Unix(3500, 0)
	dp := DownloadPath{VolumeName: "v", Rel: "user/f.bin", Source: stubDownloadSource{}}
	mk := func() *http.Request {
		return httptest.NewRequest(http.MethodGet, "/download/chunk?filename=f.bin", nil)
	}
	firstCtx := chunkRangeContext(mk(), dp, "owner", tr, 0, 262144, now)
	if n, ok := ChunkReadLengthFrom(firstCtx); !ok || n != 262144 {
		t.Fatalf("首块 ChunkReadLength=%d ok=%v want 262144", n, ok)
	}
	first, ok := syncpkg.RangeIntentFrom(firstCtx)
	if !ok || first.Offset != 0 || first.Length != 262144 || first.PromoteCache {
		t.Fatalf("首块 intent=%+v ok=%v 不应 promote", first, ok)
	}
	secondCtx := chunkRangeContext(mk(), dp, "owner", tr, 262144, 262144, now.Add(time.Second))
	second, ok := syncpkg.RangeIntentFrom(secondCtx)
	if !ok || second.Offset != 262144 || second.Length != 262144 || !second.PromoteCache {
		t.Fatalf("相邻第二块 intent=%+v ok=%v 应 promote", second, ok)
	}
	dpNoSource := DownloadPath{VolumeName: "v", Rel: "user/f.bin"}
	noSource := chunkRangeContext(mk(), dpNoSource, "owner", tr, 0, 262144, now)
	if _, ok := syncpkg.RangeIntentFrom(noSource); ok {
		t.Fatal("无外部 Source 的 chunk 不得注入 intent")
	}
}

func TestDownloadRangeContext(t *testing.T) {
	t.Parallel()
	tr := &rangeSequenceTracker{}
	now := time.Unix(3000, 0)
	dp := DownloadPath{VolumeName: "v", Rel: "user/f.bin", Source: stubDownloadSource{}}
	newReq := func(method, target, rangeHeader string) *http.Request {
		r := httptest.NewRequest(method, target, nil)
		if rangeHeader != "" {
			r.Header.Set("Range", rangeHeader)
		}
		return r
	}
	intentOf := func(r *http.Request) (syncpkg.RangeIntent, bool) {
		ctx := downloadRangeContext(r, dp, "owner", tr, now)
		return syncpkg.RangeIntentFrom(ctx)
	}

	first, ok := intentOf(newReq(http.MethodGet, "/download?filename=f.bin", "bytes=0-262143"))
	if !ok || first.Offset != 0 || first.Length != 262144 || first.PromoteCache {
		t.Fatalf("首段 intent=%+v ok=%v，应为 offset=0 len=262144 promote=false", first, ok)
	}
	now = now.Add(time.Second)
	second, ok := intentOf(newReq(http.MethodGet, "/download?filename=f.bin", "bytes=262144-524287"))
	if !ok || second.Offset != 262144 || second.Length != 262144 || !second.PromoteCache {
		t.Fatalf("相邻第二段 intent=%+v ok=%v，应为 promote=true", second, ok)
	}

	if suffix, found := intentOf(newReq(http.MethodGet, "/download?filename=f.bin", "bytes=-64")); !found {
		t.Fatal("后缀小范围也应产出 intent（长度已知）")
	} else if suffix.Offset != -1 || suffix.Length != 64 {
		t.Fatalf("后缀 intent=%+v，应为 offset=-1 len=64", suffix)
	}
	openEnded, ok := intentOf(newReq(http.MethodGet, "/download?filename=f.bin", "bytes=10-"))
	if !ok || openEnded.Offset != 10 || openEnded.Length != 0 {
		t.Fatalf("开放区间 intent=%+v ok=%v，应为 offset=10 len=0(未知)", openEnded, ok)
	}

	if _, ok := intentOf(newReq(http.MethodGet, "/download?filename=f.bin", "bytes=0-1,5-6")); ok {
		t.Fatal("多区间不得产出 intent")
	}
	rIfRange := newReq(http.MethodGet, "/download?filename=f.bin", "bytes=0-1023")
	rIfRange.Header.Set("If-Range", `"etag"`)
	if _, ok := intentOf(rIfRange); ok {
		t.Fatal("If-Range 请求不得产出 intent（ServeContent 可能改为整文件 200）")
	}
	if _, ok := intentOf(newReq(http.MethodGet, "/download?filename=f.bin&transform=thumb&width=10", "bytes=0-1023")); ok {
		t.Fatal("transform 请求不得产出 intent")
	}
	if _, ok := intentOf(newReq(http.MethodPost, "/download?filename=f.bin", "bytes=0-1023")); ok {
		t.Fatal("非 GET 不得产出 intent")
	}
	dpNoSource := DownloadPath{VolumeName: "v", Rel: "user/f.bin"}
	ctx := downloadRangeContext(newReq(http.MethodGet, "/download?filename=f.bin", "bytes=0-1023"), dpNoSource, "owner", tr, now)
	if _, ok := syncpkg.RangeIntentFrom(ctx); ok {
		t.Fatal("无外部 Source 的下载不得产出 intent（本地卷无需）")
	}
}

func TestRangeIntentMode(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		promote       bool
		length        int64
		chunkEndpoint bool
		want          string
	}{
		{name: "promote 优先", promote: true, length: 4096, chunkEndpoint: true, want: syncpkg.RangeIntentModePromote},
		{name: "download 4MiB 精确", length: syncpkg.RangeExactMaxBytes, want: syncpkg.RangeIntentModeExact},
		{name: "download 4MiB+1 普通", length: syncpkg.RangeExactMaxBytes + 1, want: syncpkg.RangeIntentModeNormal},
		{name: "chunk 4MiB-1 精确", length: syncpkg.RangeExactMaxBytes - 1, chunkEndpoint: true, want: syncpkg.RangeIntentModeExact},
		{name: "chunk 4MiB 普通", length: syncpkg.RangeExactMaxBytes, chunkEndpoint: true, want: syncpkg.RangeIntentModeNormal},
		{name: "长度未知 unknown", length: 0, want: syncpkg.RangeIntentModeUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := rangeIntentMode(tc.promote, tc.length, tc.chunkEndpoint); got != tc.want {
				t.Fatalf("rangeIntentMode=%q want %q", got, tc.want)
			}
		})
	}
}

func TestBuildDownloadRangeContextDecisions(t *testing.T) {
	t.Parallel()
	now := time.Unix(4000, 0)
	dp := DownloadPath{VolumeName: "v", Rel: "user/f.bin", Source: stubDownloadSource{}}
	reqOf := func(method, target, rangeHeader string) *http.Request {
		r := httptest.NewRequest(method, target, nil)
		if rangeHeader != "" {
			r.Header.Set("Range", rangeHeader)
		}
		return r
	}

	if _, res := buildDownloadRangeContext(reqOf(http.MethodGet, "/download", ""), dp, "o", &rangeSequenceTracker{}, now); res.mode != "" || res.skip != "" {
		t.Fatalf("非 Range 请求不应记录指标: %+v", res)
	}
	if _, res := buildDownloadRangeContext(reqOf(http.MethodGet, "/download", "bytes=0-9"), DownloadPath{VolumeName: "v", Rel: "user/f.bin"}, "o", &rangeSequenceTracker{}, now); res.skip != rangeSkipLocalVolume || res.mode != "" {
		t.Fatalf("本地卷应记 skip local_volume: %+v", res)
	}
	rIf := reqOf(http.MethodGet, "/download", "bytes=0-9")
	rIf.Header.Set("If-Range", "x")
	if _, res := buildDownloadRangeContext(rIf, dp, "o", &rangeSequenceTracker{}, now); res.skip != rangeSkipIfRange {
		t.Fatalf("If-Range 应记 skip if_range: %+v", res)
	}
	if _, res := buildDownloadRangeContext(reqOf(http.MethodGet, "/download?transform=thumb", "bytes=0-9"), dp, "o", &rangeSequenceTracker{}, now); res.skip != rangeSkipTransform {
		t.Fatalf("transform 应记 skip transform: %+v", res)
	}
	if _, res := buildDownloadRangeContext(reqOf(http.MethodPost, "/download", "bytes=0-9"), dp, "o", &rangeSequenceTracker{}, now); res.skip != rangeSkipNonGet {
		t.Fatalf("非 GET 应记 skip non_get: %+v", res)
	}
	if _, res := buildDownloadRangeContext(reqOf(http.MethodGet, "/download", "bytes=0-9,20-29"), dp, "o", &rangeSequenceTracker{}, now); res.skip != rangeSkipUnsupportedRange {
		t.Fatalf("多区间应记 skip unsupported_range: %+v", res)
	}

	tr := &rangeSequenceTracker{}
	_, res1 := buildDownloadRangeContext(reqOf(http.MethodGet, "/download", "bytes=0-262143"), dp, "o", tr, now)
	if res1.skip != "" || res1.mode != syncpkg.RangeIntentModeExact || res1.length != 262144 {
		t.Fatalf("首段应 exact: %+v", res1)
	}
	_, res2 := buildDownloadRangeContext(reqOf(http.MethodGet, "/download", "bytes=262144-524287"), dp, "o", tr, now.Add(time.Second))
	if res2.skip != "" || res2.mode != syncpkg.RangeIntentModePromote || res2.length != 262144 {
		t.Fatalf("相邻第二段应 promote: %+v", res2)
	}
	_, resBig := buildDownloadRangeContext(reqOf(http.MethodGet, "/download", "bytes=0-4194304"), dp, "o", &rangeSequenceTracker{}, now)
	if resBig.mode != syncpkg.RangeIntentModeNormal {
		t.Fatalf("4MiB+1 应 normal: %+v", resBig)
	}
}

func TestBuildChunkRangeContextDecisions(t *testing.T) {
	t.Parallel()
	now := time.Unix(4500, 0)
	dp := DownloadPath{VolumeName: "v", Rel: "user/f.bin", Source: stubDownloadSource{}}
	req := func(method string) *http.Request {
		return httptest.NewRequest(method, "/download/chunk?filename=f.bin", nil)
	}
	tr := &rangeSequenceTracker{}
	ctx1, res1 := buildChunkRangeContext(req(http.MethodGet), dp, "o", tr, 0, 262144, now)
	if res1.skip != "" || res1.mode != syncpkg.RangeIntentModeExact || res1.length != 262144 {
		t.Fatalf("chunk 首段应 exact: %+v", res1)
	}
	if n, ok := ChunkReadLengthFrom(ctx1); !ok || n != 262144 {
		t.Fatalf("chunk ctx 应携带读取长度 262144: n=%d ok=%v", n, ok)
	}
	_, res2 := buildChunkRangeContext(req(http.MethodGet), dp, "o", tr, 262144, 262144, now.Add(time.Second))
	if res2.skip != "" || res2.mode != syncpkg.RangeIntentModePromote {
		t.Fatalf("chunk 相邻第二段应 promote: %+v", res2)
	}
	if _, res := buildChunkRangeContext(req(http.MethodGet), dp, "o", &rangeSequenceTracker{}, 0, syncpkg.RangeExactMaxBytes, now); res.mode != syncpkg.RangeIntentModeNormal {
		t.Fatalf("chunk 4MiB 整块应 normal: %+v", res)
	}
	if _, res := buildChunkRangeContext(req(http.MethodGet), dp, "o", &rangeSequenceTracker{}, 0, syncpkg.RangeExactMaxBytes-1, now); res.mode != syncpkg.RangeIntentModeExact {
		t.Fatalf("chunk 4MiB-1 应 exact: %+v", res)
	}
	if _, res := buildChunkRangeContext(req(http.MethodGet), DownloadPath{VolumeName: "v", Rel: "user/f.bin"}, "o", tr, 0, 262144, now); res.skip != rangeSkipNoSource {
		t.Fatalf("chunk 无外部源应 skip no_source: %+v", res)
	}
	if _, res := buildChunkRangeContext(req(http.MethodGet), dp, "o", tr, 0, 0, now); res.skip != rangeSkipInvalidRange {
		t.Fatalf("chunk 非法长度应 skip invalid_range: %+v", res)
	}
	if _, res := buildChunkRangeContext(req(http.MethodPost), dp, "o", tr, 0, 262144, now); res.skip != rangeSkipNonGet {
		t.Fatalf("chunk 非 GET 应 skip non_get: %+v", res)
	}
}

type rangeIntentMetricCall struct {
	endpoint, mode string
	bytes          int64
}

type rangeIntentMetricsStub struct {
	fakeMetrics
	intents []rangeIntentMetricCall
	skips   []string
}

func (m *rangeIntentMetricsStub) RecordRangeIntent(endpoint, mode string, bytes int64) {
	m.intents = append(m.intents, rangeIntentMetricCall{endpoint: endpoint, mode: mode, bytes: bytes})
}
func (m *rangeIntentMetricsStub) RecordRangeIntentSkipped(endpoint, reason string) {
	m.skips = append(m.skips, endpoint+"|"+reason)
}

func TestService_RecordRangeIntentMetrics(t *testing.T) {
	t.Parallel()
	stub := &rangeIntentMetricsStub{}
	svc := &Service{rt: runtime{metrics: stub}}
	svc.recordRangeIntentResult(syncpkg.RangeIntentEndpointDownload, rangeIntentDecision{mode: syncpkg.RangeIntentModeExact, length: 1024})
	svc.recordRangeIntentResult(syncpkg.RangeIntentEndpointDownload, rangeIntentDecision{skip: rangeSkipIfRange})
	svc.recordRangeIntentResult(syncpkg.RangeIntentEndpointChunk, rangeIntentDecision{mode: syncpkg.RangeIntentModePromote, length: 262144})
	if len(stub.intents) != 2 || len(stub.skips) != 1 {
		t.Fatalf("指标记录不全: intents=%v skips=%v", stub.intents, stub.skips)
	}
	if stub.intents[0] != (rangeIntentMetricCall{endpoint: "download", mode: "exact", bytes: 1024}) ||
		stub.intents[1] != (rangeIntentMetricCall{endpoint: "download_chunk", mode: "promote", bytes: 262144}) {
		t.Fatalf("intent 指标内容不符: %v", stub.intents)
	}
	if stub.skips[0] != "download|if_range" {
		t.Fatalf("skip 指标内容不符: %v", stub.skips)
	}
	// 既有 Metrics 替身未实现可选接口 ⇒ 不得 panic。
	old := &Service{rt: runtime{metrics: &fakeMetrics{}}}
	old.recordRangeIntentResult(syncpkg.RangeIntentEndpointDownload, rangeIntentDecision{mode: syncpkg.RangeIntentModeExact, length: 1})
	old.recordRangeIntentResult(syncpkg.RangeIntentEndpointDownload, rangeIntentDecision{skip: rangeSkipIfRange})
	// 未装配 metrics ⇒ no-op。
	(&Service{}).recordRangeIntentResult(syncpkg.RangeIntentEndpointDownload, rangeIntentDecision{mode: syncpkg.RangeIntentModeExact, length: 1})
}
