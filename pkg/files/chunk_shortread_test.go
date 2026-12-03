// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// chunk_shortread_test.go 锁定「外部卷分块短读必须报错」（2026-12-03 实测缺陷）。
//
// 缺陷：`serveExternalChunk` 用 `io.ReadAll(io.LimitReader(seeker, length))` 读块，但
// **不校验 len(data) == length**，而响应头 `Content-Length` 写的是请求的 `length`
// ⇒ 底层短读（窗口流提前 EOF / 远端对象被截断）时响应体比头短：
//   - 客户端 `io.ReadFull` 得到 `unexpected EOF` ⇒ 该块重试（侥幸正确）；
//   - 但若短读恰好发生在**末块**且客户端按 EOF 收尾 ⇒ **静默损坏**。
//
// 修复：读到不足即 500（fail-closed），绝不用短数据冒充完整块。

import (
	"context"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// shortReadSeeker 只提供 avail 字节，再读即 EOF（模拟截断/窗口提前结束）。
type shortReadSeeker struct {
	avail int64
	pos   int64
}

func (s *shortReadSeeker) Read(p []byte) (int, error) {
	if s.pos >= s.avail {
		return 0, io.EOF
	}
	n := int64(len(p))
	if s.pos+n > s.avail {
		n = s.avail - s.pos
	}
	for i := int64(0); i < n; i++ {
		p[i] = 'x'
	}
	s.pos += n
	return int(n), nil
}

func (s *shortReadSeeker) Seek(off int64, whence int) (int64, error) {
	if whence == io.SeekStart {
		s.pos = off
	}
	return s.pos, nil
}

func (s *shortReadSeeker) Close() error { return nil }

// fakeShortSource 是 DownloadSource 替身：声称 size，但只给 avail 字节。
type fakeShortSource struct {
	size  int64
	avail int64
}

type stubFileInfo struct {
	size int64
}

func (s stubFileInfo) Name() string       { return "x.bin" }
func (s stubFileInfo) Size() int64        { return s.size }
func (s stubFileInfo) Mode() fs.FileMode  { return 0o644 }
func (s stubFileInfo) ModTime() time.Time { return time.Time{} }
func (s stubFileInfo) IsDir() bool        { return false }
func (s stubFileInfo) Sys() any           { return nil }

func (f *fakeShortSource) Stat(context.Context) (fs.FileInfo, error) {
	return stubFileInfo{size: f.size}, nil
}

func (f *fakeShortSource) Open(context.Context) (SeekReadCloser, error) {
	return &shortReadSeeker{avail: f.avail}, nil
}

// TestServeExternalChunkShortReadFails 断言：底层只给一半数据 ⇒ 必须非 200。
func TestServeExternalChunkShortReadFails(t *testing.T) {
	t.Parallel()
	const wantLen = int64(4096)
	src := &fakeShortSource{size: 1 << 20, avail: wantLen / 2}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/download/chunk", nil)
	s := &Service{}
	dp := DownloadPath{Filename: "x.bin", Source: src}
	s.serveExternalChunk(rec, req, dp, 0, wantLen)
	if rec.Code == http.StatusOK {
		t.Fatalf("短读必须非 200（否则客户端拿到短体 ⇒ 静默损坏）；实际 %d 体长 %d",
			rec.Code, rec.Body.Len())
	}
}
