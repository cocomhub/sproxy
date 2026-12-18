// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// transform_download_test.go 钉住 `/download?transform=` 的两条不变量（此前缺陷）：
//
//	① 原文件句柄必须被关闭（OpenPath 契约：调用方负责 Close）——transform 分支此前
//	   `serveTransform` 后**早返回未关句柄**（非 transform 分支在下方 Close）⇒ 每次
//	   `?transform=` 下载泄漏一个句柄；
//	② 派生内容（生成 / 缓存命中路径）必须计入下载计量（全局 + per-owner + 卷 IO）——
//	   此前 serveTransform / serveTransformFromCache 全程无 RecordDownload*，而回退分支经
//	   serveVerifiedFallback → finishDownload 已计 ⇒ 用量报告与卷 IO 指标系统性少计。
//
// 变异：去掉 read.go transform 分支的 `of.File.Close()` → TestDownload_Transform_ClosesSourceHandle 红；
// 去掉 serveTransform / serveTransformFromCache 里的 recordDownloadSuccess → 两条计量用例红。

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// tracingSource 是 DownloadSource 替身：统计 Open 出来的流被 Close 的次数（句柄泄漏断言用）。
type tracingSource struct {
	data   []byte
	closes atomic.Int64
}

func (s *tracingSource) Stat(context.Context) (fs.FileInfo, error) {
	return fakeFileInfo{name: "f.txt", size: int64(len(s.data)), modTime: time.Unix(0, 0)}, nil
}

func (s *tracingSource) Open(context.Context) (SeekReadCloser, error) {
	return &tracingSeeker{data: s.data, closes: &s.closes}, nil
}

// tracingSeeker 是内存 ReadSeeker+Closer；Close 时累加计数（观测句柄是否被调用方关闭）。
type tracingSeeker struct {
	data   []byte
	off    int64
	closes *atomic.Int64
}

func (t *tracingSeeker) Read(p []byte) (int, error) {
	if t.off >= int64(len(t.data)) {
		return 0, io.EOF
	}
	n := copy(p, t.data[t.off:])
	t.off += int64(n)
	return n, nil
}

func (t *tracingSeeker) Seek(offset int64, whence int) (int64, error) {
	var next int64
	switch whence {
	case io.SeekStart:
		next = offset
	case io.SeekCurrent:
		next = t.off + offset
	case io.SeekEnd:
		next = int64(len(t.data)) + offset
	default:
		return t.off, errFakeSeekWhence
	}
	if next < 0 {
		return t.off, errFakeSeekNegative
	}
	t.off = next
	return t.off, nil
}

func (t *tracingSeeker) Close() error {
	t.closes.Add(1)
	return nil
}

// TestDownload_Transform_ClosesSourceHandle：`?transform=` 下载后原文件句柄必须被关闭
// （OpenPath 契约「调用方负责 Close」）。此前 transform 分支早返回未关句柄 ⇒ 本用例红。
func TestDownload_Transform_ClosesSourceHandle(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	src := &tracingSource{data: []byte("hello transform lifecycle payload")}
	env.resolveDownloadPath = func(*http.Request) (DownloadPath, error) {
		return DownloadPath{Filename: "f.txt", VolumeName: "secret", Source: src}, nil
	}
	env.rebuild()

	req := readReq("alice", "GET", "/download?filename=f.txt&transform=gzip")
	rr := httptest.NewRecorder()
	env.svc.Download(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("transform 下载应 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if got := src.closes.Load(); got != 1 {
		t.Fatalf("transform 下载后原文件句柄应被关闭恰好一次（OpenPath 契约），got closes=%d", got)
	}
}

// TestDownload_Transform_RecordsDownloadMetrics：transform 生成路径成功下发派生内容 ⇒
// 必须按**实际下发字节**计全局 + per-owner + 卷 IO（此前全程无计量 ⇒ 本用例红）。
func TestDownload_Transform_RecordsDownloadMetrics(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.metrics = &fakeMetrics{}
	src := &tracingSource{data: []byte("hello transform metrics payload")}
	env.resolveDownloadPath = func(*http.Request) (DownloadPath, error) {
		return DownloadPath{Filename: "f.txt", VolumeName: "secret", Source: src}, nil
	}
	env.rebuild()

	req := readReq("alice", "GET", "/download?filename=f.txt&transform=gzip")
	rr := httptest.NewRecorder()
	env.svc.Download(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("transform 下载应 200, got %d: %s", rr.Code, rr.Body.String())
	}
	want := int64(rr.Body.Len())
	if want == 0 {
		t.Fatal("派生响应应有内容字节")
	}
	if env.metrics.downloadCalls != 1 || env.metrics.downloadBytes != want {
		t.Fatalf("transform 派生下载应记全局计量一次 %d 字节, got calls=%d bytes=%d",
			want, env.metrics.downloadCalls, env.metrics.downloadBytes)
	}
	if env.metrics.downloadOwnerCalls != 1 || env.metrics.downloadOwner != "alice" || env.metrics.downloadOwnerBytes != want {
		t.Fatalf("transform 派生下载应记 per-owner(alice) %d 字节, got calls=%d owner=%q bytes=%d",
			want, env.metrics.downloadOwnerCalls, env.metrics.downloadOwner, env.metrics.downloadOwnerBytes)
	}
	if env.metrics.volumeIODownloadOK != 1 || env.metrics.volumeIODownloadVolume != "secret" {
		t.Fatalf("transform 派生下载应记卷 IO 成功一次（卷 secret）, got ok=%d vol=%q",
			env.metrics.volumeIODownloadOK, env.metrics.volumeIODownloadVolume)
	}
}

// TestDownload_TransformCacheHit_RecordsDownloadMetrics：派生缓存命中路径同样是一次成功
// 下发 ⇒ 必须计下载计量（此前缓存命中无任何计量 ⇒ 本用例红：两次请求后 calls 只应为 2）。
func TestDownload_TransformCacheHit_RecordsDownloadMetrics(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.metrics = &fakeMetrics{}
	const body = "cache me via transform gzip please"
	writeUserFile(t, env, "alice", "user/c.txt", body)
	tnt := env.tenantFor("alice")
	env.resolveDownloadPath = func(*http.Request) (DownloadPath, error) {
		return DownloadPath{Filename: "c.txt", VolumeName: "main", Tenant: tnt, Rel: "user/c.txt"}, nil
	}
	env.rebuild()

	// 第一次：未命中 → 生成并落缓存。
	first := httptest.NewRecorder()
	env.svc.Download(first, readReq("alice", "GET", "/download?filename=c.txt&transform=gzip"))
	if first.Code != http.StatusOK {
		t.Fatalf("首次 transform 下载应 200, got %d: %s", first.Code, first.Body.String())
	}
	want := int64(first.Body.Len())

	// 第二次：命中派生缓存（内容应与首次一致）。
	second := httptest.NewRecorder()
	env.svc.Download(second, readReq("alice", "GET", "/download?filename=c.txt&transform=gzip"))
	if second.Code != http.StatusOK {
		t.Fatalf("缓存命中下载应 200, got %d: %s", second.Code, second.Body.String())
	}
	if !bytes.Equal(first.Body.Bytes(), second.Body.Bytes()) {
		t.Fatalf("缓存命中内容应与首次生成一致：first=%d bytes second=%d bytes", first.Body.Len(), second.Body.Len())
	}
	if env.metrics.downloadCalls != 2 || env.metrics.downloadBytes != want*2 {
		t.Fatalf("两次 transform 下载（生成 + 缓存命中）应记全局计量两次 %d 字节, got calls=%d bytes=%d",
			want*2, env.metrics.downloadCalls, env.metrics.downloadBytes)
	}
	if env.metrics.downloadOwnerCalls != 2 || env.metrics.downloadOwnerBytes != want*2 {
		t.Fatalf("两次 transform 下载应各记 per-owner(alice) 一次, got calls=%d bytes=%d",
			env.metrics.downloadOwnerCalls, env.metrics.downloadOwnerBytes)
	}
}
