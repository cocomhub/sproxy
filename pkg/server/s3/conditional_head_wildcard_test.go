// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestS3Head_IfNoneMatchWildcardWithoutETag 锁定 GET/HEAD 在 `If-None-Match: *` 上的一致语义：
// 通配符匹配「存在任何当前表示」，不依赖是否存过 ETag（非 S3 写入的对象无 s3_etag）。
// 旧实现 HEAD 的 notModified 在 etag=="" 时直接 false ⇒ 200；而 GET（ServeContent）回 304。
func TestS3Head_IfNoneMatchWildcardWithoutETag(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	// 直接用 raw 写（不经 PUT）⇒ 无 s3_etag sidecar。
	f.writeUserFile("no-etag.bin", []byte("body"))

	deliver := func(method string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/s3/no-etag.bin", nil)
		signRequest(req, nil, time.Now(), testS3SKHex())
		req.Header.Set("If-None-Match", "*")
		rec := httptest.NewRecorder()
		f.svc.Handler(rec, req)
		return rec
	}
	if rec := deliver(http.MethodGet); rec.Code != http.StatusNotModified {
		t.Fatalf("GET If-None-Match:* 应 304, got %d body=%q", rec.Code, rec.Body.String())
	}
	rec := deliver(http.MethodHead)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("HEAD If-None-Match:* 应 304（与 GET 一致）, got %d", rec.Code)
	}
	// 不存在对象：If-None-Match:* 不满足 304 条件 ⇒ 404。
	req := httptest.NewRequest(http.MethodHead, "/s3/absent.bin", nil)
	signRequest(req, nil, time.Now(), testS3SKHex())
	req.Header.Set("If-None-Match", "*")
	ar := httptest.NewRecorder()
	f.svc.Handler(ar, req)
	if ar.Code != http.StatusNotFound {
		t.Fatalf("HEAD 不存在 + If-None-Match:* 应 404, got %d", ar.Code)
	}
}
