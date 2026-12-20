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
