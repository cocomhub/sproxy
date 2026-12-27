// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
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
		{"if-none-match 不命中时忽略 if-modified-since", map[string]string{"x-amz-copy-source": "/src-cond.bin", "x-amz-copy-source-if-none-match": `"other"`, "x-amz-copy-source-if-modified-since": time.Now().Add(time.Hour).UTC().Format(http.TimeFormat)}, http.StatusOK},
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

// TestCopyObject_DestinationPreconditions 锁定 CopyObject（PUT + x-amz-copy-source）也必须遵守
// **目标**的 If-None-Match / If-Match 条件头（与普通 PutObject 同语义）：
// 此前 s3DispatchObject 见 copy-source 直接走 s3CopyObject，目标条件被静默忽略 ⇒
// If-Match 保护并发更新失效、If-None-Match:* 仍覆盖已有目标。
func TestCopyObject_DestinationPreconditions(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	put := f.do(http.MethodPut, "/s3/dst-cond-src.bin", []byte("NEW-SRC"), true)
	if put.Code != http.StatusCreated {
		t.Fatalf("PUT src = %d body=%q", put.Code, put.Body.String())
	}

	newDst := func(name string) string {
		t.Helper()
		rec := f.do(http.MethodPut, "/s3/"+name, []byte("OLD"), true)
		if rec.Code != http.StatusCreated {
			t.Fatalf("PUT %s = %d body=%q", name, rec.Code, rec.Body.String())
		}
		return rec.Header().Get("ETag")
	}

	// 目标已存在：If-None-Match:* 与 If-Match 失配均 412 且不覆盖。
	for i, headers := range []map[string]string{
		{"If-None-Match": "*"},
		{"If-Match": `"wrong-etag"`},
	} {
		dst := fmt.Sprintf("dst-cond-guard-%d.bin", i)
		newDst(dst)
		hdrs := map[string]string{"x-amz-copy-source": "/dst-cond-src.bin"}
		maps.Copy(hdrs, headers)
		rec := f.putCopyHeaders(dst, hdrs)
		if rec.Code != http.StatusPreconditionFailed {
			t.Fatalf("目标条件 %v 应 412, got %d body=%q", headers, rec.Code, rec.Body.String())
		}
		if got := f.readUserFile(t, dst); got != "OLD" {
			t.Fatalf("目标条件 %v 失败后不得覆盖目标, got %q", headers, got)
		}
	}

	// 目标已存在 + If-Match 匹配 ⇒ 200 覆盖为源内容。
	dstOK := "dst-cond-match.bin"
	etag := newDst(dstOK)
	rec := f.putCopyHeaders(dstOK, map[string]string{
		"x-amz-copy-source": "/dst-cond-src.bin", "If-Match": etag,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("If-Match 匹配应 200, got %d body=%q", rec.Code, rec.Body.String())
	}
	if got := f.readUserFile(t, dstOK); got != "NEW-SRC" {
		t.Fatalf("If-Match 匹配后应覆盖为源内容, got %q", got)
	}

	// 目标不存在 + If-None-Match:* ⇒ 200 创建。
	rec = f.putCopyHeaders("dst-cond-create.bin", map[string]string{
		"x-amz-copy-source": "/dst-cond-src.bin", "If-None-Match": "*",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("目标不存在 If-None-Match:* 应 200, got %d body=%q", rec.Code, rec.Body.String())
	}
	if got := f.readUserFile(t, "dst-cond-create.bin"); got != "NEW-SRC" {
		t.Fatalf("创建目标内容 = %q", got)
	}
}

// TestPutObject_IfNoneMatchQuotedStarNotWildcard 锁定 If-None-Match 的通配符识别只认
// 独立 `*` token：ETag 引号内允许含 `*`，不能因 strings.Contains(raw, "*") 把
// `"abc*def"` 当通配符（对象存在就误回 412）。
func TestPutObject_IfNoneMatchQuotedStarNotWildcard(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	rec := f.do(http.MethodPut, "/s3/star-etag.bin", []byte("v1"), true)
	if rec.Code != http.StatusCreated {
		t.Fatalf("PUT v1 = %d body=%q", rec.Code, rec.Body.String())
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("PUT 应回 ETag")
	}
	// 含 `*` 但**不等于**当前 ETag 的（带引号）ETag：条件成立 ⇒ 允许覆盖。
	rec = f.doWithHeader(http.MethodPut, "/s3/star-etag.bin", []byte("v2"), true,
		"If-None-Match", strings.TrimSuffix(etag, `"`)+`*x"`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("含 * 的普通 ETag 不匹配不应 412, got %d body=%q", rec.Code, rec.Body.String())
	}
	if got := f.readUserFile(t, "star-etag.bin"); got != "v2" {
		t.Fatalf("覆盖后内容 = %q", got)
	}
	// 真正的通配符仍拒绝覆盖。
	rec = f.doWithHeader(http.MethodPut, "/s3/star-etag.bin", []byte("v3"), true, "If-None-Match", "*")
	if rec.Code != http.StatusPreconditionFailed {
		t.Fatalf("If-None-Match:* 已存在应 412, got %d", rec.Code)
	}
}
