// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"bytes"
	"net/http"
	"testing"
)

// TestGetObject_EncryptedVolumeRangeAndConditions 锁定 at-rest 加密卷 S3 GET 与明文卷同语义：
// Content-Length=明文长、Range 206、ETag/304 条件请求（此前加密分支只整对象 io.Copy）。
func TestGetObject_EncryptedVolumeRangeAndConditions(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	if err := f.root.SetEncryption(bytes.Repeat([]byte{0x5a}, 32)); err != nil {
		t.Fatalf("SetEncryption: %v", err)
	}
	body := make([]byte, 512*1024+123)
	for i := range body {
		body[i] = byte((i*19 + 5) & 255)
	}
	put := f.do(http.MethodPut, "/s3/enc-obj.bin", body, true)
	if put.Code != http.StatusCreated {
		t.Fatalf("PUT = %d body=%q", put.Code, put.Body.String())
	}
	etag := put.Header().Get("ETag")
	if etag == "" {
		t.Fatal("PUT 应返回 ETag")
	}

	get := f.do(http.MethodGet, "/s3/enc-obj.bin", nil, true)
	if get.Code != http.StatusOK {
		t.Fatalf("GET = %d body=%q", get.Code, get.Body.String())
	}
	if got := get.Header().Get("Content-Length"); got != "524411" {
		t.Fatalf("GET Content-Length=%q want 524411（明文长）", got)
	}
	if !bytes.Equal(get.Body.Bytes(), body) {
		t.Fatalf("GET body len=%d want=%d", get.Body.Len(), len(body))
	}

	rg := f.doHeaders(http.MethodGet, "/s3/enc-obj.bin", nil, map[string]string{"Range": "bytes=100-199"})
	if rg.Code != http.StatusPartialContent {
		t.Fatalf("GET Range = %d want 206 body=%q", rg.Code, rg.Body.String())
	}
	if !bytes.Equal(rg.Body.Bytes(), body[100:200]) {
		t.Fatalf("Range body mismatch len=%d", rg.Body.Len())
	}
	if got := rg.Header().Get("Content-Range"); got != "bytes 100-199/524411" {
		t.Fatalf("Content-Range=%q", got)
	}

	if rec := f.doHeaders(http.MethodGet, "/s3/enc-obj.bin", nil, map[string]string{"If-None-Match": etag}); rec.Code != http.StatusNotModified {
		t.Fatalf("GET If-None-Match = %d want 304", rec.Code)
	}
	head := f.do(http.MethodHead, "/s3/enc-obj.bin", nil, true)
	if head.Code != http.StatusOK || head.Header().Get("Content-Length") != "524411" || head.Header().Get("ETag") != etag {
		t.Fatalf("HEAD = %d CL=%q ETag=%q", head.Code, head.Header().Get("Content-Length"), head.Header().Get("ETag"))
	}
}
