// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// chunk_range_contract_test.go 钉住 `/download/chunk` 的**区间响应契约**（2026-12-04 实测）：
//
//   - 空文件 ⇒ 200 + `Content-Length: 0` + **不发 Content-Range**
//     （历史缺陷：`bytes 0--1/0` 非法 —— first>last，且 `/0` 是零长度；RFC 7233 不允许）；
//   - 越界 offset ⇒ **416**（不是 200 空体，也不是 500）；
//   - length 超剩余长度 ⇒ 截断到文件尾（Content-Range 的 end 必须与实发字节一致）；
//   - 非法 offset/length（负数/0/非数字）⇒ **400**。

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// getChunk 发一次 /download/chunk 请求（装配了解析器：dirsEnv 默认 nil 会零值解引用）。
func getChunk(t *testing.T, env *dirsEnv, query string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/download/chunk?"+query, nil)
	req.Header.Set("X-Test-Actor", "alice")
	rr := httptest.NewRecorder()
	env.svc.DownloadChunk(rr, req)
	return rr
}

// TestDownloadChunk_EmptyFileNoContentRange 空文件不得发非法的 `bytes 0--1/0`。
func TestDownloadChunk_EmptyFileNoContentRange(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()
	withFileResolve(t, env, "alice")
	if _, err := env.svc.WriteFile(t.Context(), WriteFileInput{
		Owner: "alice", RemotePath: "empty.bin", ExpectedChecksum: sha256Hex(nil),
	}, strings.NewReader("")); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	rr := getChunk(t, env, "filename=empty.bin&offset=0&length=4")
	if rr.Code != http.StatusOK {
		t.Fatalf("空文件分块应 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Range"); got != "" {
		t.Fatalf("空文件不得发 Content-Range（历史值 %q 非法：first>last 且 /0）", got)
	}
	if got := rr.Header().Get("Content-Length"); got != "0" {
		t.Fatalf("空文件 Content-Length 应为 0, got %q", got)
	}
	if rr.Body.Len() != 0 {
		t.Fatalf("空文件不得有响应体, got %d 字节", rr.Body.Len())
	}
}

// TestDownloadChunk_OffsetBeyondEnd416 越界 offset ⇒ 416（不是 200 空体/500）。
func TestDownloadChunk_OffsetBeyondEnd416(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()
	withFileResolve(t, env, "alice")
	if _, err := env.svc.WriteFile(t.Context(), WriteFileInput{
		Owner: "alice", RemotePath: "abc.bin", ExpectedChecksum: sha256Hex([]byte("abc")),
	}, strings.NewReader("abc")); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	rr := getChunk(t, env, "filename=abc.bin&offset=3&length=4")
	if rr.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("offset==size 应 416, got %d: %s", rr.Code, rr.Body.String())
	}
}

// TestDownloadChunk_LengthTruncatedToEOF length 超过剩余 ⇒ 截断且 Content-Range 与实发一致。
func TestDownloadChunk_LengthTruncatedToEOF(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()
	withFileResolve(t, env, "alice")
	const body = "abcdef"
	if _, err := env.svc.WriteFile(t.Context(), WriteFileInput{
		Owner: "alice", RemotePath: "six.bin", ExpectedChecksum: sha256Hex([]byte(body)),
	}, strings.NewReader(body)); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	rr := getChunk(t, env, "filename=six.bin&offset=2&length=999")
	if rr.Code != http.StatusOK {
		t.Fatalf("应 200, got %d: %s", rr.Code, rr.Body.String())
	}
	// 2..5 共 4 字节。
	if got := rr.Header().Get("Content-Range"); got != "bytes 2-5/6" {
		t.Fatalf("Content-Range = %q, want \"bytes 2-5/6\"（必须与实发字节一致）", got)
	}
	if rr.Body.String() != "cdef" {
		t.Fatalf("body = %q, want \"cdef\"", rr.Body.String())
	}
}

// TestServeExternalChunk_EmptyFileNoContentRange 锁定**外部卷**分块下载的零字节文件契约与
// 本地路径一致：200 + `Content-Length: 0` + **不发 Content-Range**。
//
// 回归来源（2026-12-04 同批缺陷的另一半）：`chunkReadParams`（本地路径）已改用
// setEmptyChunkHeaders，但 serveExternalChunk（外部卷路径）仍调
// `setChunkResponseHeaders(…,0,0,0)` ⇒ `Content-Range: bytes 0--1/0`（first>last 且 /0，
// RFC 7233 非法）。同一批修复只覆盖了一条路径，另一条被漏掉。
func TestServeExternalChunk_EmptyFileNoContentRange(t *testing.T) {
	t.Parallel()
	src := &fakeShortSource{size: 0, avail: 0}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/download/chunk", nil)
	s := &Service{}
	dp := DownloadPath{Filename: "empty.bin", Source: src}
	s.serveExternalChunk(rec, req, dp, 0, 4096)
	if rec.Code != http.StatusOK {
		t.Fatalf("外部卷空文件分块应 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Range"); got != "" {
		t.Fatalf("外部卷空文件不得发 Content-Range（历史值 %q 非法：first>last 且 /0）", got)
	}
	if got := rec.Header().Get("Content-Length"); got != "0" {
		t.Fatalf("外部卷空文件 Content-Length 应为 0, got %q", got)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("外部卷空文件不得有响应体, got %d 字节", rec.Body.Len())
	}
}

// TestDownloadChunk_InvalidParams400 非法 offset/length ⇒ 400。
func TestDownloadChunk_InvalidParams400(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()
	withFileResolve(t, env, "alice")
	if _, err := env.svc.WriteFile(t.Context(), WriteFileInput{
		Owner: "alice", RemotePath: "p.bin", ExpectedChecksum: sha256Hex([]byte("x")),
	}, strings.NewReader("x")); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	for _, q := range []string{
		"filename=p.bin&offset=-1",
		"filename=p.bin&length=0",
		"filename=p.bin&length=-5",
		"filename=p.bin&offset=abc",
	} {
		if rr := getChunk(t, env, q); rr.Code != http.StatusBadRequest {
			t.Fatalf("%s 应 400, got %d: %s", q, rr.Code, rr.Body.String())
		}
	}
}
