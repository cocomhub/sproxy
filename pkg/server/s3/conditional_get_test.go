// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func (f *testFixture) doHeaders(method, target string, body []byte, headers map[string]string) *httptest.ResponseRecorder {
	f.t.Helper()
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req := httptest.NewRequest(method, target, rdr)
	signRequest(req, body, time.Now(), testS3SKHex())
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	f.svc.Handler(rec, req)
	return rec
}

// TestConditionalHeadGet 锁定 HEAD/GET 条件请求：
//   - If-Modified-Since 未变更 ⇒ 304（此前误读请求头的 Last-Modified ⇒ 恒 200）；
//   - If-Match 不匹配 ⇒ 412，匹配 ⇒ 200。
func TestConditionalHeadGet(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	put := f.do(http.MethodPut, "/s3/cond.bin", []byte("conditional-body"), true)
	if put.Code != http.StatusCreated {
		t.Fatalf("PUT = %d body=%q", put.Code, put.Body.String())
	}
	etag := put.Header().Get("ETag")
	if etag == "" {
		t.Fatal("PUT 应返回 ETag")
	}
	future := time.Now().Add(time.Hour).UTC().Format(http.TimeFormat)

	if got := f.doHeaders(http.MethodHead, "/s3/cond.bin", nil, map[string]string{"If-Modified-Since": future}); got.Code != http.StatusNotModified {
		t.Fatalf("HEAD If-Modified-Since 未变更应 304, got %d", got.Code)
	}
	if got := f.doHeaders(http.MethodHead, "/s3/cond.bin", nil, map[string]string{"If-Match": `"wrong-etag"`}); got.Code != http.StatusPreconditionFailed {
		t.Fatalf("HEAD If-Match 不匹配应 412, got %d", got.Code)
	}
	if got := f.doHeaders(http.MethodHead, "/s3/cond.bin", nil, map[string]string{"If-Match": etag}); got.Code != http.StatusOK {
		t.Fatalf("HEAD If-Match 匹配应 200, got %d", got.Code)
	}
	if got := f.doHeaders(http.MethodGet, "/s3/cond.bin", nil, map[string]string{"If-Match": `"wrong-etag"`}); got.Code != http.StatusPreconditionFailed {
		t.Fatalf("GET If-Match 不匹配应 412, got %d body=%q", got.Code, got.Body.String())
	}
	ok := f.doHeaders(http.MethodGet, "/s3/cond.bin", nil, map[string]string{"If-Match": etag})
	if ok.Code != http.StatusOK || ok.Body.String() != "conditional-body" {
		t.Fatalf("GET If-Match 匹配应 200 内容一致, got %d %q", ok.Code, ok.Body.String())
	}
}

// TestConditionalIfUnmodifiedSince 锁定 GetObject/HeadObject 的 If-Unmodified-Since：
// 对象在给定时间之后被修改 ⇒ 412；未修改 ⇒ 200；If-Match 存在时忽略该时间条件（RFC/S3）；
// 非法日期头忽略（按 RFC 宽松处理）。
func TestConditionalIfUnmodifiedSince(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	put := f.do(http.MethodPut, "/s3/ius.bin", []byte("if-unmodified-body"), true)
	if put.Code != http.StatusCreated {
		t.Fatalf("PUT = %d body=%q", put.Code, put.Body.String())
	}
	etag := put.Header().Get("ETag")
	if etag == "" {
		t.Fatal("PUT 应返回 ETag")
	}
	future := time.Now().Add(time.Hour).UTC().Format(http.TimeFormat)
	past := time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat)

	for _, method := range []string{http.MethodGet, http.MethodHead} {
		if got := f.doHeaders(method, "/s3/ius.bin", nil, map[string]string{"If-Unmodified-Since": future}); got.Code != http.StatusOK {
			t.Fatalf("%s 未修改（future）应 200, got %d", method, got.Code)
		}
		if got := f.doHeaders(method, "/s3/ius.bin", nil, map[string]string{"If-Unmodified-Since": past}); got.Code != http.StatusPreconditionFailed {
			t.Fatalf("%s 已修改（past）应 412, got %d body=%q", method, got.Code, got.Body.String())
		}
		if got := f.doHeaders(method, "/s3/ius.bin", nil, map[string]string{"If-Unmodified-Since": "not-a-date"}); got.Code != http.StatusOK {
			t.Fatalf("%s 非法日期应忽略, got %d", method, got.Code)
		}
		// If-Match 优先：匹配时忽略 If-Unmodified-Since（不得仍因 past 拒绝）。
		if got := f.doHeaders(method, "/s3/ius.bin", nil, map[string]string{
			"If-Match": etag, "If-Unmodified-Since": past,
		}); got.Code != http.StatusOK {
			t.Fatalf("%s If-Match 匹配应忽略 If-Unmodified-Since, got %d", method, got.Code)
		}
	}
}

// TestConditionalIfNoneMatchWeakETag RFC 7232 §3.2：If-None-Match 使用**弱比较** —
// 弱校验器 W/"etag" 与当前强 ETag 视为匹配 ⇒ 存在对象时必须 412（PUT）/304（HEAD/GET）。
// 旧实现 checkIfNoneMatch/notModified 用 NormalizeETag（未剥 W/）⇒ W/"etag" 被当不匹配，
// PUT 静默覆盖既有对象、HEAD 返回 200。
func TestConditionalIfNoneMatchWeakETag(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	put := f.do(http.MethodPut, "/s3/weak-none.bin", []byte("v1"), true)
	if put.Code != http.StatusCreated {
		t.Fatalf("PUT = %d body=%q", put.Code, put.Body.String())
	}
	etag := put.Header().Get("ETag")
	if etag == "" {
		t.Fatal("PUT 应返回 ETag")
	}
	weak := "W/" + etag
	if got := f.doHeaders(http.MethodHead, "/s3/weak-none.bin", nil, map[string]string{"If-None-Match": weak}); got.Code != http.StatusNotModified {
		t.Fatalf("HEAD If-None-Match 弱 ETag 应 304, got %d", got.Code)
	}
	if got := f.doHeaders(http.MethodGet, "/s3/weak-none.bin", nil, map[string]string{"If-None-Match": weak}); got.Code != http.StatusNotModified {
		t.Fatalf("GET If-None-Match 弱 ETag 应 304, got %d", got.Code)
	}
	if got := f.doHeaders(http.MethodPut, "/s3/weak-none.bin", []byte("v2"), map[string]string{"If-None-Match": weak}); got.Code != http.StatusPreconditionFailed {
		t.Fatalf("PUT If-None-Match 弱 ETag 应 412, got %d", got.Code)
	}
	if got := f.doHeaders(http.MethodGet, "/s3/weak-none.bin", nil, nil); got.Code != http.StatusOK || got.Body.String() != "v1" {
		t.Fatalf("412 不得覆盖既有对象, got %d %q", got.Code, got.Body.String())
	}
}
