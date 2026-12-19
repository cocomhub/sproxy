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
	if tr.observe("k", 0, 1024, now) {
		t.Fatal("首个区间不得直接 promote")
	}
	if !tr.observe("k", 1024, 2048, now.Add(time.Second)) {
		t.Fatal("相邻第二段应 promote")
	}
	if !tr.observe("k", 2048, 3072, now.Add(2*time.Second)) {
		t.Fatal("连续相邻第三段应持续 promote")
	}
	if tr.observe("k", 5000, 6000, now.Add(3*time.Second)) {
		t.Fatal("非相邻跳转应重置（不 promote）")
	}
	if !tr.observe("k", 6000, 7000, now.Add(4*time.Second)) {
		t.Fatal("跳转后的相邻段应重新 promote")
	}
	if tr.observe("k", 7000, 8000, now.Add(4*time.Second+rangeSequenceTTL+time.Second)) {
		t.Fatal("TTL 过期后的相邻段应重置（不 promote）")
	}
	if tr.observe("other", 1024, 2048, now.Add(5*time.Second)) {
		t.Fatal("不同 key 不应互相 promote")
	}
}

func TestRangeSequenceTracker_BoundedEntries(t *testing.T) {
	t.Parallel()
	tr := &rangeSequenceTracker{}
	now := time.Unix(2000, 0)
	for i := 0; i < rangeSequenceMaxEntries+100; i++ {
		tr.observe("k"+string(rune('a'+i%26))+"-"+time.Duration(i).String(), 0, 1, now.Add(time.Duration(i)*time.Millisecond))
	}
	tr.mu.Lock()
	n := len(tr.entries)
	tr.mu.Unlock()
	if n > rangeSequenceMaxEntries {
		t.Fatalf("tracker 条目上限失守: %d > %d", n, rangeSequenceMaxEntries)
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

	first, ok := intentOf(newReq(http.MethodGet, "/download?filename=f.bin", "bytes=0-1023"))
	if !ok || first.Offset != 0 || first.Length != 1024 || first.PromoteCache {
		t.Fatalf("首段 intent=%+v ok=%v，应为 offset=0 len=1024 promote=false", first, ok)
	}
	now = now.Add(time.Second)
	second, ok := intentOf(newReq(http.MethodGet, "/download?filename=f.bin", "bytes=1024-2047"))
	if !ok || second.Offset != 1024 || second.Length != 1024 || !second.PromoteCache {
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
