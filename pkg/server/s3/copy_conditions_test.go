// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func (f *testFixture) putCopyHeaders(dst string, headers map[string]string) *httptest.ResponseRecorder {
	f.t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/s3/"+dst, nil)
	signRequest(req, nil, time.Now(), testS3SKHex())
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	f.svc.Handler(rec, req)
	return rec
}

func TestCopyObject_SourcePreconditions(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	srcBody := []byte("copy-source-conditions")
	put := f.do(http.MethodPut, "/s3/src-cond.bin", srcBody, true)
	if put.Code != http.StatusCreated {
		t.Fatalf("PUT source = %d body=%q", put.Code, put.Body.String())
	}
	srcETag := put.Header().Get("ETag")
	if srcETag == "" {
		t.Fatal("PUT source 应返回 ETag")
	}

	cases := []struct {
		name    string
		headers map[string]string
		want    int
	}{
		{"if-match 失配", map[string]string{"x-amz-copy-source": "/src-cond.bin", "x-amz-copy-source-if-match": `"wrong"`}, http.StatusPreconditionFailed},
		{"if-match 匹配", map[string]string{"x-amz-copy-source": "/src-cond.bin", "x-amz-copy-source-if-match": srcETag}, http.StatusOK},
		{"if-match 匹配时忽略 if-unmodified-since", map[string]string{"x-amz-copy-source": "/src-cond.bin", "x-amz-copy-source-if-match": srcETag, "x-amz-copy-source-if-unmodified-since": time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat)}, http.StatusOK},
		{"if-none-match 命中", map[string]string{"x-amz-copy-source": "/src-cond.bin", "x-amz-copy-source-if-none-match": srcETag}, http.StatusPreconditionFailed},
		{"if-none-match 不命中", map[string]string{"x-amz-copy-source": "/src-cond.bin", "x-amz-copy-source-if-none-match": `"other"`}, http.StatusOK},
		{"if-modified-since 未修改", map[string]string{"x-amz-copy-source": "/src-cond.bin", "x-amz-copy-source-if-modified-since": time.Now().Add(time.Hour).UTC().Format(http.TimeFormat)}, http.StatusPreconditionFailed},
		{"if-modified-since 已修改", map[string]string{"x-amz-copy-source": "/src-cond.bin", "x-amz-copy-source-if-modified-since": time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat)}, http.StatusOK},
		{"if-unmodified-since 已修改", map[string]string{"x-amz-copy-source": "/src-cond.bin", "x-amz-copy-source-if-unmodified-since": time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat)}, http.StatusPreconditionFailed},
		{"if-unmodified-since 未修改", map[string]string{"x-amz-copy-source": "/src-cond.bin", "x-amz-copy-source-if-unmodified-since": time.Now().Add(time.Hour).UTC().Format(http.TimeFormat)}, http.StatusOK},
	}
	for i, tc := range cases {
		dst := fmt.Sprintf("dst-cond-%d.bin", i)
		rec := f.putCopyHeaders(dst, tc.headers)
		if rec.Code != tc.want {
			t.Fatalf("%s: status=%d want %d body=%q", tc.name, rec.Code, tc.want, rec.Body.String())
		}
		if tc.want == http.StatusOK && f.readUserFile(t, dst) != string(srcBody) {
			t.Fatalf("%s: 目标内容不符", tc.name)
		}
		if tc.want != http.StatusOK && f.exists("user/"+dst) {
			t.Fatalf("%s: 412 不应创建目标", tc.name)
		}
	}
}

func TestUploadPartCopy_SourcePreconditions(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	put := f.do(http.MethodPut, "/s3/src-upc-cond.bin", []byte("upc-source"), true)
	srcETag := put.Header().Get("ETag")
	if put.Code != http.StatusCreated || srcETag == "" {
		t.Fatalf("PUT source = %d etag=%q", put.Code, srcETag)
	}
	uploadID := f.initiate("dst-upc-cond.bin")
	req := httptest.NewRequest(http.MethodPut, "/s3/dst-upc-cond.bin?partNumber=1&uploadId="+uploadID, nil)
	signRequest(req, nil, time.Now(), testS3SKHex())
	req.Header.Set("x-amz-copy-source", "/src-upc-cond.bin")
	req.Header.Set("x-amz-copy-source-if-match", `"wrong"`)
	rec := httptest.NewRecorder()
	f.svc.Handler(rec, req)
	if rec.Code != http.StatusPreconditionFailed {
		t.Fatalf("UploadPartCopy if-match 失配 = %d want 412 body=%q", rec.Code, rec.Body.String())
	}
	if f.exists(f.partRel(uploadID, 1)) {
		t.Fatal("条件失败不应生成 part")
	}
}
