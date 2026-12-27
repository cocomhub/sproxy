// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"compress/gzip"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestGzipMiddleware_TableDriven(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		acceptEncoding string
		body           string
		wantGzip       bool
	}{
		{
			name:           "gzip_compression",
			acceptEncoding: "gzip",
			body:           "hello",
			wantGzip:       true,
		},
		{
			name:           "no_accept_encoding",
			acceptEncoding: "",
			body:           "hello",
			wantGzip:       false,
		},
		{
			name:           "deflate_only",
			acceptEncoding: "deflate",
			body:           "hello",
			wantGzip:       false,
		},
		{
			name:           "identity",
			acceptEncoding: "identity",
			body:           "hello",
			wantGzip:       false,
		},
		{
			name:           "multiple_encodings_with_gzip",
			acceptEncoding: "gzip, deflate, br",
			body:           "gzip compression test",
			wantGzip:       true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(tt.body))
			})

			mw := GzipMiddleware(slog.Default())
			handler := mw(inner)

			rec := httptest.NewRecorder()
			req := httptest.NewRequest("GET", "/", nil)
			if tt.acceptEncoding != "" {
				req.Header.Set("Accept-Encoding", tt.acceptEncoding)
			}

			handler.ServeHTTP(rec, req)

			assertGzipResult(t, rec, tt.body, tt.wantGzip)
		})
	}
}

// assertGzipResult 验证 gzip 中间件的响应是否符合预期。
func assertGzipResult(t *testing.T, rec *httptest.ResponseRecorder, wantBody string, wantGzip bool) {
	t.Helper()
	if wantGzip {
		assertGzipCompressedResult(t, rec, wantBody)
	} else {
		assertGzipPlainResult(t, rec, wantBody)
	}
}

// assertGzipCompressedResult 断言响应已 gzip 压缩且解压后等于 wantBody。
func assertGzipCompressedResult(t *testing.T, rec *httptest.ResponseRecorder, wantBody string) {
	t.Helper()
	if enc := rec.Header().Get("Content-Encoding"); enc != "gzip" {
		t.Fatalf("expected Content-Encoding: gzip, got: %q", enc)
	}
	found := slices.Contains(rec.Header().Values("Vary"), "Accept-Encoding")
	if !found {
		t.Fatal("expected Vary: Accept-Encoding header")
	}
	gr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatalf("failed to create gzip reader: %v", err)
	}
	defer gr.Close()
	body, err := io.ReadAll(gr)
	if err != nil {
		t.Fatalf("failed to read decompressed body: %v", err)
	}
	if string(body) != wantBody {
		t.Fatalf("expected decompressed body %q, got: %q", wantBody, string(body))
	}
}

// assertGzipPlainResult 断言响应未压缩且完整等于 wantBody。
func assertGzipPlainResult(t *testing.T, rec *httptest.ResponseRecorder, wantBody string) {
	t.Helper()
	if enc := rec.Header().Get("Content-Encoding"); enc != "" {
		t.Fatalf("expected no Content-Encoding, got: %q", enc)
	}
	if rec.Body.String() != wantBody {
		t.Fatalf("expected body %q, got: %q", wantBody, rec.Body.String())
	}
}

// 保留 WriteHeader+status 的独立测试（无法 table-driven 化）
func TestGzipMiddleware_WriteHeaderAndFlush(t *testing.T) {
	t.Parallel()

	// Test with error status (should NOT be gzipped per middleware logic)
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(msgNotFound))
	})

	mw := GzipMiddleware(slog.Default())
	handler := mw(inner)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Accept-Encoding", "gzip")

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rec.Code)
	}

	// Error responses (400+) are NOT compressed; body should be plain text
	if rec.Header().Get("Content-Encoding") == "gzip" {
		t.Fatal("expected no Content-Encoding: gzip for error response")
	}
	if body := rec.Body.String(); body != msgNotFound {
		t.Fatalf("expected 'not found', got: %q", body)
	}
}

func TestGzipMiddleware_WriteHeaderAndFlush_Success(t *testing.T) {
	t.Parallel()
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("hello world"))
	})

	mw := GzipMiddleware(slog.Default())
	handler := mw(inner)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Accept-Encoding", "gzip")

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	gr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatalf("failed to create gzip reader: %v", err)
	}
	defer gr.Close()
	body, _ := io.ReadAll(gr)
	if string(body) != "hello world" {
		t.Fatalf("expected 'hello world', got: %q", string(body))
	}
}

func TestGzipMiddleware_NilLogger(t *testing.T) {
	t.Parallel()
	// GzipMiddleware(nil) should not panic
	mw := GzipMiddleware(nil)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Accept-Encoding", "gzip")

	handler.ServeHTTP(rec, req)

	if enc := rec.Header().Get("Content-Encoding"); enc != "gzip" {
		t.Fatalf("expected Content-Encoding: gzip, got: %q", enc)
	}
	gr, _ := gzip.NewReader(rec.Body)
	defer gr.Close()
	body, _ := io.ReadAll(gr)
	if string(body) != "ok" {
		t.Fatalf("expected 'ok', got: %q", string(body))
	}
}

func TestGzipMiddleware_NoAcceptEncoding(t *testing.T) {
	t.Parallel()
	// 验证在不传 Accept-Encoding 时 Content-Encoding 为空且 body 为原文
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("plain text"))
	})
	mw := GzipMiddleware(slog.Default())
	handler := mw(inner)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	handler.ServeHTTP(rec, req)

	if enc := rec.Header().Get("Content-Encoding"); enc != "" {
		t.Fatalf("expected no Content-Encoding, got: %q", enc)
	}
	if !strings.Contains(rec.Body.String(), "plain") {
		t.Fatalf("expected 'plain' in body, got: %q", rec.Body.String())
	}
}

// TestGzipSkipRequest_FileResponsePaths 文件响应面必须跳过 gzip（P1 对抗评审）：
// Content-Type 在 handler 内才设置，前置白名单看不到；若不跳过，可信卷读校验在 200 头
// 之后失败时 gzip 会把「已校验前缀」打成无 Content-Length 的合法 gzip 流 → 静默截断。
func TestGzipSkipRequest_FileResponsePaths(t *testing.T) {
	t.Parallel()
	for _, p := range []string{"/download", "/download/chunk", "/s3/bucket/key", "/dav", "/dav/x"} {
		r := httptest.NewRequest("GET", p, nil)
		r.Header.Set("Accept-Encoding", "gzip")
		if !gzipSkipRequest(httptest.NewRecorder(), r) {
			t.Fatalf("%s 应跳过 gzip（二进制文件响应）", p)
		}
	}
	for _, p := range []string{"/api/tasks", "/api/files"} {
		r := httptest.NewRequest("GET", p, nil)
		r.Header.Set("Accept-Encoding", "gzip")
		if gzipSkipRequest(httptest.NewRecorder(), r) {
			t.Fatalf("%s 不应跳过 gzip", p)
		}
	}
}

// TestGzipMiddleware_SkipsShareBinaryResponses 锁定分享文件响应面跳过 gzip：
// /s/ 下响应携带 Content-Length/Last-Modified/Range（二进制文件），若被 gzip 包装，
// HEAD 会变成 Content-Encoding: gzip + Content-Length=20（空 gzip 流长度），GET 丢长度。
func TestGzipMiddleware_SkipsShareBinaryResponses(t *testing.T) {
	t.Parallel()
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", "5")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write([]byte("hello"))
		}
	})
	h := GzipMiddleware(slog.Default())(inner)
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, "/s/token", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		h.ServeHTTP(rec, req)
		if rec.Header().Get("Content-Encoding") != "" {
			t.Fatalf("%s /s/token 不得 gzip: Content-Encoding=%q", method, rec.Header().Get("Content-Encoding"))
		}
		if rec.Header().Get("Content-Length") != "5" {
			t.Fatalf("%s /s/token Content-Length=%q want 5", method, rec.Header().Get("Content-Length"))
		}
		if method == http.MethodGet && rec.Body.String() != "hello" {
			t.Fatalf("GET /s/token body=%q want hello", rec.Body.String())
		}
	}
}

// TestGzipMiddleware_SkipsBinaryStreamingEndpoints 锁定二进制/区间语义端点跳过 gzip：
//   - /api/volumes/export 是流式 tar（二进制，不应被压缩改变流/长度语义）；
//   - /api/audit/cold/seg 带 Content-Length/Content-Range 的原始 NDJSON 字节区间（HEAD 也会因
//     空 gzip 流被改写 Content-Length）。
func TestGzipMiddleware_SkipsBinaryStreamingEndpoints(t *testing.T) {
	t.Parallel()
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", "5")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write([]byte("hello"))
		}
	})
	h := GzipMiddleware(slog.Default())(inner)
	for _, path := range []string{"/api/volumes/export", "/api/audit/cold/seg"} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(method, path, nil)
			req.Header.Set("Accept-Encoding", "gzip")
			h.ServeHTTP(rec, req)
			if rec.Header().Get("Content-Encoding") != "" {
				t.Fatalf("%s %s 不得 gzip: Content-Encoding=%q", method, path, rec.Header().Get("Content-Encoding"))
			}
			if rec.Header().Get("Content-Length") != "5" {
				t.Fatalf("%s %s Content-Length=%q want 5", method, path, rec.Header().Get("Content-Length"))
			}
			if method == http.MethodGet && rec.Body.String() != "hello" {
				t.Fatalf("%s %s body=%q want hello", method, path, rec.Body.String())
			}
		}
	}
}
