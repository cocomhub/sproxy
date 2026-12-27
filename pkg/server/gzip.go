// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"compress/gzip"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/cocomhub/sproxy/internal/slogutil"
)

type gzipResponseWriter struct {
	io.Writer
	http.ResponseWriter
	statusCode  int
	wroteHeader bool
}

// actor 透传（actorCarrier）：auth 把 actor 写入本包装器，requestLog 外层读取。
func (w *gzipResponseWriter) setActor(a string) {
	if c, ok := w.ResponseWriter.(actorCarrier); ok {
		c.setActor(a)
	}
}

func (w *gzipResponseWriter) actor() string {
	if c, ok := w.ResponseWriter.(actorCarrier); ok {
		return c.actor()
	}
	return ""
}

func (w *gzipResponseWriter) WriteHeader(statusCode int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	w.statusCode = statusCode
	if statusCode == http.StatusNoContent ||
		statusCode == http.StatusPartialContent ||
		statusCode == http.StatusNotModified ||
		statusCode >= 400 {
		w.ResponseWriter.WriteHeader(statusCode)
		return
	}
	w.ResponseWriter.Header().Set("Content-Encoding", "gzip")
	w.ResponseWriter.Header().Del("Content-Length")
	w.ResponseWriter.Header().Set("Vary", "Accept-Encoding")
	w.ResponseWriter.WriteHeader(statusCode)
}

func (w *gzipResponseWriter) Write(b []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if w.statusCode >= 400 {
		return w.ResponseWriter.Write(b)
	}
	return w.Writer.Write(b)
}

func (w *gzipResponseWriter) Flush() {
	if w.statusCode < 400 {
		if f, ok := w.Writer.(interface{ Flush() }); ok {
			f.Flush()
		}
	}
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// GzipMiddleware 返回一个 HTTP 中间件，对客户端支持 gzip 的所有响应体进行 gzip 压缩。
// 注意：内容类型不限于文本；对所有 Accept-Encoding 包含 gzip 的请求均压缩。
// 注意：gzipResponseWriter 未实现 http.Hijacker。如果后续需要与支持劫持的 Handler（如隧道/tunnel handler）
// 配合使用，应重写该中间件使其在劫持场景下跳过 gzip 压缩。
// gzipContentTypes 是可自动 gzip 的 Content-Type 白名单（前缀匹配，文本/JSON 类）。
var gzipContentTypes = []string{
	"text/",
	contentTypeJSON,
	"application/xml",
	"application/javascript",
	"application/x-javascript",
	"application/wasm",
	"image/svg+xml",
}

// gzipEligible 判断 Content-Type 是否可自动 gzip（前缀白名单）。
// text/event-stream（SSE）显式排除：流式事件被 gzip 缓冲会断流挂起。
func gzipEligible(ct string) bool {
	ct = strings.ToLower(strings.TrimSpace(ct))
	if strings.HasPrefix(ct, "text/event-stream") {
		return false
	}
	for _, p := range gzipContentTypes {
		if strings.HasPrefix(ct, p) {
			return true
		}
	}
	return false
}

func GzipMiddleware(logger *slog.Logger) func(http.Handler) http.Handler {
	log := slogutil.Default(logger)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if gzipSkipRequest(w, r) {
				// 客户端不支持 gzip / WebSocket/SSE 升级面 / Content-Type 白名单外 → 透传。
				next.ServeHTTP(w, r)
				return
			}
			gw, err := gzip.NewWriterLevel(w, gzip.DefaultCompression)
			if err != nil {
				next.ServeHTTP(w, r)
				return
			}
			gzw := &gzipResponseWriter{Writer: gw, ResponseWriter: w}
			next.ServeHTTP(gzw, r)
			if gzw.statusCode >= 400 {
				return
			}
			if err := gw.Close(); err != nil {
				log.Warn("关闭 gzip writer 失败", "error", err)
			}
		})
	}
}

// gzipSkipRequest 判断请求是否应跳过 gzip 压缩：客户端不支持 gzip、WebSocket 升级面
// （/ws）、SSE 流式（/api/events）、或 Content-Type 不在白名单（非文本类）。
func gzipSkipRequest(w http.ResponseWriter, r *http.Request) bool {
	if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		return true
	}
	// WebSocket 升级面跳过（/ws 路径）：gzip writer 吞掉 Hijacker 会致升级失败
	// （101→501，e2e relay ws 实测）；普通文件下载不受影响。
	if r.URL.Path == "/ws" || strings.HasPrefix(r.URL.Path, "/ws/") {
		return true
	}
	// SSE 流式跳过（/api/events）：gzip 缓冲断流挂起（Content-Type 在 handler 内才设置，
	// 前置白名单判断看不到 text/event-stream）。
	if r.URL.Path == "/api/events" || strings.HasPrefix(r.URL.Path, "/api/events/") {
		return true
	}
	// 文件响应强跳过（/download、/download/chunk、S3 网关、WebDAV）：这些响应的
	// Content-Type 在 handler 内才设置（前置白名单看不到），若不跳过会被 gzip；当可信卷
	// 读校验在 200 头之后失败时，gzip 会把「已通过校验的前缀」打成**格式完整合法**且
	// 无 Content-Length 的 gzip 流（无截断信号）→ 客户端静默拿到不完整文件，fail-closed
	// 承诺被中间件击穿（P1 对抗评审）。跳过后二进制响应原样透传（Content-Length 保留）。
	if fileResponsePath(r.URL.Path) {
		return true
	}
	// Content-Type 白名单（按内容类型自动 gzip；非文本类不压缩）。
	if ct := w.Header().Get(headerContentType); ct != "" && !gzipEligible(ct) {
		return true
	}
	return false
}

// fileResponsePath 报告路径是否为二进制文件响应面（跳过 gzip，保证 Content-Length
// 可判截断与校验失败可被客户端感知）。
func fileResponsePath(p string) bool {
	switch {
	case p == "/download", strings.HasPrefix(p, "/download/"):
		return true
	case strings.HasPrefix(p, "/s3/"):
		return true
	case p == "/dav", strings.HasPrefix(p, "/dav/"):
		return true
	case strings.HasPrefix(p, "/s/"):
		// 分享文件响应同样可能是二进制/大文件且依赖 Content-Length/Range；gzip 会把
		// HEAD 的 Content-Length 改成空 gzip 流长度（20）并破坏 GET 长度语义。
		return true
	}
	return false
}
