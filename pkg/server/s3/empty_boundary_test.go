// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

// empty_boundary_test.go 钉住 S3 网关的**零长度边界**（2026-12-04，「区间/长度协议第一边界」审计）：
//
//   - `PUT` 空对象（0 字节）⇒ 200 + ETag = md5("") + 之后 `GET` 能读到 0 字节；
//   - 空对象带 `Range: bytes=0-` ⇒ **416**（不是 200 空体，也不发 `bytes 0--1/0`）；
//   - 空对象带 `Range: bytes=0-0` ⇒ **416**（同上）；
//   - 分块上传的 **0 字节 part** 允许（与 AWS 一致：最后一块可小于 5 MiB）；
//   - `CompleteMultipartUpload` 的 **空 Parts 列表** ⇒ 400（不静默成功）。

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// doWithHeader 直调 Handler 并追加一个自定义请求头（夹具 do() 不支持自定义头）。
func (f *testFixture) doWithHeader(method, target string, body []byte, sign bool, header, value string) *httptest.ResponseRecorder {
	f.t.Helper()
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req := httptest.NewRequest(method, target, rdr)
	req.Header.Set(header, value)
	if sign {
		signRequest(req, body, time.Now(), testS3SKHex())
	}
	rec := httptest.NewRecorder()
	f.svc.Handler(rec, req)
	return rec
}

// TestS3_EmptyObjectPutThenGet 空对象 PUT/GET 的完整往返。
func TestS3_EmptyObjectPutThenGet(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)

	rec := f.do(http.MethodPut, "/s3/bucket/empty.bin", nil, true)
	if rec.Code != http.StatusCreated {
		t.Fatalf("PUT 空对象应 200, got %d: %s", rec.Code, rec.Body.String())
	}
	emptyMD5 := md5.Sum(nil)
	wantETag := `"` + hex.EncodeToString(emptyMD5[:]) + `"`
	if got := rec.Header().Get("ETag"); got != wantETag {
		t.Fatalf("空对象 ETag = %q, want %q（md5 空串）", got, wantETag)
	}

	rec = f.do(http.MethodGet, "/s3/bucket/empty.bin", nil, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET 空对象应 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("空对象响应体应为 0 字节, got %d", rec.Body.Len())
	}
	if got := rec.Header().Get("Content-Length"); got != "" && got != "0" {
		t.Fatalf("空对象 Content-Length 应为 0（或省略）, got %q", got)
	}
}

// TestS3_EmptyObjectRange_416 空对象的任何 Range 都不满足 ⇒ 416，且不发非法 Content-Range。
func TestS3_EmptyObjectRange_416(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	if rec := f.do(http.MethodPut, "/s3/bucket/empty2.bin", nil, true); rec.Code != http.StatusCreated {
		t.Fatalf("PUT 应 201, got %d", rec.Code)
	}
	for _, rng := range []string{"bytes=0-", "bytes=0-0", "bytes=-1"} {
		req := http.MethodGet
		_ = req
		rec := f.doWithHeader(http.MethodGet, "/s3/bucket/empty2.bin", nil, true, "Range", rng)
		if rec.Code != http.StatusRequestedRangeNotSatisfiable {
			t.Fatalf("空对象 Range=%q 应 416, got %d: %s", rng, rec.Code, rec.Body.String())
		}
		if cr := rec.Header().Get("Content-Range"); strings.Contains(cr, "--1") {
			t.Fatalf("不得发非法 Content-Range, got %q", cr)
		}
	}
}

// TestS3_EmptyPartAllowed_EmptyPartsListRejected 0 字节 part 允许；空 Parts 列表 ⇒ 400。
func TestS3_EmptyPartAllowed_EmptyPartsListRejected(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)

	uploadID := "up-empty-part"
	target := "/s3/bucket/mp.bin?uploads&uploadId=" + uploadID
	rec := f.do(http.MethodPost, target, nil, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("CreateMultipartUpload 应 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// 0 字节 part：应被接受（AWS 语义：最后一块可小于 5 MiB）。
	rec = f.do(http.MethodPut, "/s3/bucket/mp.bin?uploadId="+uploadID+"&partNumber=1", nil, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("0 字节 part 应 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// 空 Parts 列表 ⇒ 400（不得静默成功）。
	body := []byte(`<CompleteMultipartUpload></CompleteMultipartUpload>`)
	rec = f.do(http.MethodPost, "/s3/bucket/mp.bin?uploadId="+uploadID, body, true)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("空 Parts 列表应 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

// TestS3_RangeRequest_206And416 单对象 GET 的 Range 必须真正生效（2026-12-04 审计）。
//
// 缺陷：此前 GET 忽略 `Range` 头、一律整对象 200 ⇒ S3 SDK 分段下载/断点续传拿到的
// 「区间响应」其实是全量，客户端若按请求区间使用就会错位。
func TestS3_RangeRequest_206And416(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	body := []byte("0123456789")
	if rec := f.do(http.MethodPut, "/s3/bucket/r.bin", body, true); rec.Code != http.StatusCreated {
		t.Fatalf("PUT 应 201, got %d: %s", rec.Code, rec.Body.String())
	}

	// ① 命中区间 ⇒ 206 + Content-Range + 只下发该段。
	rec := f.doWithHeader(http.MethodGet, "/s3/bucket/r.bin", nil, true, "Range", "bytes=2-5")
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("Range 请求应 206, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Range"); got != "bytes 2-5/10" {
		t.Fatalf("Content-Range = %q, want \"bytes 2-5/10\"", got)
	}
	if rec.Body.String() != "2345" {
		t.Fatalf("区间内容 = %q, want \"2345\"", rec.Body.String())
	}

	// ② 不可满足 ⇒ 416 + `bytes */10`。
	rec = f.doWithHeader(http.MethodGet, "/s3/bucket/r.bin", nil, true, "Range", "bytes=99-")
	if rec.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("越界 Range 应 416, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Range"); got != "bytes */10" {
		t.Fatalf("416 Content-Range = %q, want \"bytes */10\"", got)
	}

	// ③ 无 Range ⇒ 200 全量（零回归）。
	rec = f.do(http.MethodGet, "/s3/bucket/r.bin", nil, true)
	if rec.Code != http.StatusOK || rec.Body.String() != string(body) {
		t.Fatalf("无 Range 应 200 全量, got %d %q", rec.Code, rec.Body.String())
	}
}
