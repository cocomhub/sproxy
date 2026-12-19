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
