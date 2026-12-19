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

	// 用夹具的 initiate（服务端**自己**生成 uploadId；客户端传入的会被忽略）。
	uploadID := f.initiate("bucket/mp.bin")

	// 0 字节 part：应被接受（AWS 语义：最后一块可小于 5 MiB）。
	rec := f.do(http.MethodPut, "/s3/bucket/mp.bin?uploadId="+uploadID+"&partNumber=1", nil, true)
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

// TestS3_ZeroSuffixRange_416 锁定 S3 GET 的 `Range: bytes=-0` 也是不可满足区间 ⇒ 416，
// 不能返回 206 空体 + 起止倒置的 Content-Range。
func TestS3_ZeroSuffixRange_416(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	if rec := f.do(http.MethodPut, "/s3/bucket/zs.bin", []byte("0123456789"), true); rec.Code != http.StatusCreated {
		t.Fatalf("PUT 应 201, got %d: %s", rec.Code, rec.Body.String())
	}
	rec := f.doWithHeader(http.MethodGet, "/s3/bucket/zs.bin", nil, true, "Range", "bytes=-0")
	if rec.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("bytes=-0 应 416, got %d: cr=%q body=%q", rec.Code, rec.Header().Get("Content-Range"), rec.Body.String())
	}
	if cr := rec.Header().Get("Content-Range"); cr == "bytes 10-9/10" {
		t.Fatalf("不得返回倒置 Content-Range: %q", cr)
	}
}

// TestS3Head_ReportsLastModifiedAndETag HEAD 必须给出「同步判定所需的两个值」。
//
// 缺陷（2026-12-04 审计）：HEAD 此前只有 `Content-Length` ⇒ `rclone`/`aws s3 sync`
// 这类「size+modtime 决定是否复制」的工具拿不到时间（表现为每次重传 / no modtime 警告），
// 也拿不到与 PUT 响应一致的 ETag。
func TestS3Head_ReportsLastModifiedAndETag(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)

	put := f.do(http.MethodPut, "/s3/bucket/h.bin", []byte("hello"), true)
	if put.Code != http.StatusCreated {
		t.Fatalf("PUT 应 201, got %d: %s", put.Code, put.Body.String())
	}
	wantETag := put.Header().Get("ETag")
	if wantETag == "" {
		t.Fatal("PUT 应返回 ETag")
	}

	rec := f.do(http.MethodHead, "/s3/bucket/h.bin", nil, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("HEAD 应 200, got %d", rec.Code)
	}
	if got := rec.Header().Get("ETag"); got != wantETag {
		t.Fatalf("HEAD ETag = %q, want %q（必须与 PUT 一致）", got, wantETag)
	}
	lm := rec.Header().Get("Last-Modified")
	if lm == "" {
		t.Fatal("HEAD 必须返回 Last-Modified（同步工具的判定依据）")
	}
	if _, err := http.ParseTime(lm); err != nil {
		t.Fatalf("Last-Modified 不可解析: %q", lm)
	}
	if got := rec.Header().Get("Accept-Ranges"); got != "bytes" {
		t.Fatalf("Accept-Ranges = %q, want bytes", got)
	}
	if got := rec.Header().Get("Content-Length"); got != "5" {
		t.Fatalf("Content-Length = %q, want 5", got)
	}
}

// TestS3Head_NoETagWhenUnknown 没有落过 sidecar ETag 的对象**不得**编一个出来。
func TestS3Head_NoETagWhenUnknown(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	f.writeUserFile("EXAMPLE-plain.txt", []byte("body")) // 绕过 S3 PUT ⇒ 无 s3_etag

	rec := f.do(http.MethodHead, "/s3/EXAMPLE-plain.txt", nil, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("HEAD 应 200, got %d", rec.Code)
	}
	if got := rec.Header().Get("ETag"); got != "" {
		t.Fatalf("未记录过 ETag 的对象 HEAD 不得返回 ETag, got %q", got)
	}
}

// TestS3_ConditionalRequests_304 `If-None-Match` / `If-Modified-Since` 命中 ⇒ 304（GET 与 HEAD）。
func TestS3_ConditionalRequests_304(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)

	put := f.do(http.MethodPut, "/s3/bucket/c.bin", []byte("conditional"), true)
	etag := put.Header().Get("ETag")
	head := f.do(http.MethodHead, "/s3/bucket/c.bin", nil, true)
	lastMod := head.Header().Get("Last-Modified")

	// GET + If-None-Match ⇒ 304
	rec := f.doWithHeader(http.MethodGet, "/s3/bucket/c.bin", nil, true, "If-None-Match", etag)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("GET If-None-Match 应 304, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("304 不得带 body, got %d 字节", rec.Body.Len())
	}

	// HEAD + If-None-Match ⇒ 304
	rec = f.doWithHeader(http.MethodHead, "/s3/bucket/c.bin", nil, true, "If-None-Match", etag)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("HEAD If-None-Match 应 304, got %d", rec.Code)
	}

	// GET + If-Modified-Since（= Last-Modified）⇒ 304
	rec = f.doWithHeader(http.MethodGet, "/s3/bucket/c.bin", nil, true, "If-Modified-Since", lastMod)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("GET If-Modified-Since 应 304, got %d", rec.Code)
	}

	// 不匹配的 ETag ⇒ 200 全量（不得误判 304）
	rec = f.doWithHeader(http.MethodGet, "/s3/bucket/c.bin", nil, true, "If-None-Match", `"deadbeef"`)
	if rec.Code != http.StatusOK || rec.Body.String() != "conditional" {
		t.Fatalf("ETag 不匹配应 200 全量, got %d %q", rec.Code, rec.Body.String())
	}
}

// TestS3Head_ETagMatchesMultipartComplete multipart 完成后的 HEAD ETag 必须等于
// CompleteMultipartUpload 返回的**复合 ETag**（`<md5>-<n>`）。
//
// 为什么需要专门锁：复合 ETag 无法从内容 md5 反推（`-n` 与「对 part-md5 列表再做 md5」
// 都是协议细节）⇒ 不在完成时落盘就只能在 HEAD 里说谎（给一个与 PUT/complete 矛盾的校验器）。
func TestS3Head_ETagMatchesMultipartComplete(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	key := "dir/EXAMPLE-mphead.bin"
	uploadID := f.initiate(key)

	parts := map[int][]byte{1: []byte("hello "), 2: []byte("world")}
	etags := map[int]string{}
	for _, num := range []int{1, 2} {
		rec := f.putPart(key, uploadID, num, parts[num])
		if rec.Code != http.StatusOK {
			t.Fatalf("part%d = %d body=%q", num, rec.Code, rec.Body.String())
		}
		etags[num] = NormalizeETag(rec.Header().Get("ETag"))
	}
	rec := f.complete(key, uploadID, []CompletePart{
		{PartNumber: 1, ETag: `"` + etags[1] + `"`},
		{PartNumber: 2, ETag: etags[2]},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("complete = %d body=%q", rec.Code, rec.Body.String())
	}
	want := md5Hex(append([]byte(mustMD5Bytes(t, parts[1])), mustMD5Bytes(t, parts[2])...)) + "-2"

	head := f.do(http.MethodHead, "/s3/"+key, nil, true)
	if head.Code != http.StatusOK {
		t.Fatalf("HEAD 应 200, got %d", head.Code)
	}
	if got := head.Header().Get("ETag"); got != `"`+want+`"` {
		t.Fatalf("HEAD ETag = %q, want %q（必须与 complete 响应一致）", got, `"`+want+`"`)
	}
}

// TestS3_ConditionalWrites 条件写/条件删（乐观并发）必须按 S3 语义拒绝。
//
// `If-None-Match: *` 是 S3 上唯一**原子**的「不存在才创建」；缺了它两个客户端同时写同一键
// 会静默互相覆盖、双方都收到 200。
func TestS3_ConditionalWrites(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)

	// ① 对象不存在 + If-None-Match:* ⇒ 创建成功，ETag 与随后 HEAD 一致。
	rec := f.doWithHeader(http.MethodPut, "/s3/c1.bin", []byte("v1"), true, "If-None-Match", "*")
	if rec.Code != http.StatusCreated {
		t.Fatalf("If-None-Match:* 首次创建应 201, got %d: %s", rec.Code, rec.Body.String())
	}
	etag1 := rec.Header().Get("ETag")
	head := f.do(http.MethodHead, "/s3/c1.bin", nil, true)
	if head.Header().Get("ETag") != etag1 {
		t.Fatalf("条件创建后 HEAD ETag = %q, want %q（必须一致）", head.Header().Get("ETag"), etag1)
	}

	// ② 对象已存在 + If-None-Match:* ⇒ 412（且不覆盖原内容）。
	rec = f.doWithHeader(http.MethodPut, "/s3/c1.bin", []byte("v2-should-not-land"), true, "If-None-Match", "*")
	if rec.Code != http.StatusPreconditionFailed {
		t.Fatalf("已存在时 If-None-Match:* 应 412, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := f.do(http.MethodGet, "/s3/c1.bin", nil, true).Body.String(); got != "v1" {
		t.Fatalf("412 不得覆盖原内容, got %q", got)
	}

	// ③ If-Match 匹配 ⇒ 允许覆盖；不匹配 ⇒ 412。
	rec = f.doWithHeader(http.MethodPut, "/s3/c1.bin", []byte("v3"), true, "If-Match", etag1)
	if rec.Code != http.StatusCreated {
		t.Fatalf("If-Match 匹配应 201, got %d: %s", rec.Code, rec.Body.String())
	}
	etag3 := rec.Header().Get("ETag")
	rec = f.doWithHeader(http.MethodPut, "/s3/c1.bin", []byte("v4"), true, "If-Match", etag1)
	if rec.Code != http.StatusPreconditionFailed {
		t.Fatalf("If-Match 过期应 412, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := f.do(http.MethodGet, "/s3/c1.bin", nil, true).Body.String(); got != "v3" {
		t.Fatalf("412 后内容应为 v3, got %q", got)
	}

	// ④ 条件删除：If-Match 不匹配 ⇒ 412（对象仍在）；匹配 ⇒ 204。
	rec = f.doWithHeader(http.MethodDelete, "/s3/c1.bin", nil, true, "If-Match", etag1)
	if rec.Code != http.StatusPreconditionFailed {
		t.Fatalf("删除时 If-Match 过期应 412, got %d", rec.Code)
	}
	if f.do(http.MethodHead, "/s3/c1.bin", nil, true).Code != http.StatusOK {
		t.Fatal("412 后对象必须仍存在")
	}
	rec = f.doWithHeader(http.MethodDelete, "/s3/c1.bin", nil, true, "If-Match", etag3)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("删除时 If-Match 匹配应 204, got %d: %s", rec.Code, rec.Body.String())
	}

	// ⑤ ETag **不可知**（对象由非 S3 路径写入，无 sidecar）⇒ If-Match 必须 fail-closed 拒绝：
	// 无法证明匹配时放行，条件写就退化成无条件写（并发保护归零）。
	f.writeUserFile("EXAMPLE-no-etag.bin", []byte("raw"))
	rec = f.doWithHeader(http.MethodPut, "/s3/EXAMPLE-no-etag.bin", []byte("overwrite"), true, "If-Match", `"unknown"`)
	if rec.Code != http.StatusPreconditionFailed {
		t.Fatalf("ETag 不可知时 If-Match 应 412, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := f.readUserFile(t, "EXAMPLE-no-etag.bin"); got != "raw" {
		t.Fatalf("412 不得覆盖, got %q", got)
	}
}
