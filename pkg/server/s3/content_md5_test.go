// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"bytes"
	"crypto/md5"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func contentMD5(data []byte) string {
	sum := md5.Sum(data)
	return base64.StdEncoding.EncodeToString(sum[:])
}

// TestPutObject_ContentMD5 锁定 PutObject 的 Content-MD5 校验：
// 正确摘要 ⇒ 201；摘要不匹配/非法格式 ⇒ 400 且不落对象（已有对象不得被覆盖）。
func TestPutObject_ContentMD5(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	body := []byte("content-md5-protected-body")

	// 正确摘要：201 且内容一致。
	req := httptest.NewRequest(http.MethodPut, "/s3/md5-good.bin", bytes.NewReader(body))
	signRequest(req, body, time.Now(), testS3SKHex())
	req.Header.Set("Content-MD5", contentMD5(body))
	rec := httptest.NewRecorder()
	f.svc.Handler(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("正确 Content-MD5 应 201, got %d body=%q", rec.Code, rec.Body.String())
	}
	if got := f.readUserFile(t, "md5-good.bin"); got != string(body) {
		t.Fatalf("落盘内容不符: %q", got)
	}

	// 摘要不匹配：400 且不创建新对象。
	req = httptest.NewRequest(http.MethodPut, "/s3/md5-bad.bin", bytes.NewReader(body))
	signRequest(req, body, time.Now(), testS3SKHex())
	req.Header.Set("Content-MD5", contentMD5([]byte("different-body")))
	rec = httptest.NewRecorder()
	f.svc.Handler(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("摘要不匹配应 400, got %d body=%q", rec.Code, rec.Body.String())
	}
	if f.exists("user/md5-bad.bin") {
		t.Fatal("摘要不匹配不得落盘对象")
	}

	// 摘要不匹配覆盖已有对象：400 且保留旧内容。
	req = httptest.NewRequest(http.MethodPut, "/s3/md5-good.bin", bytes.NewReader([]byte("new-body")))
	newBody := []byte("new-body")
	signRequest(req, newBody, time.Now(), testS3SKHex())
	req.Header.Set("Content-MD5", contentMD5(body))
	rec = httptest.NewRecorder()
	f.svc.Handler(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("覆盖写摘要不匹配应 400, got %d", rec.Code)
	}
	if got := f.readUserFile(t, "md5-good.bin"); got != string(body) {
		t.Fatalf("失败写不得覆盖旧内容: got %q", got)
	}

	// 非法格式（非 base64 / 长度不足）：400 且不创建。
	for _, hdr := range []string{"not-base64!!!", base64.StdEncoding.EncodeToString([]byte("short"))} {
		req = httptest.NewRequest(http.MethodPut, "/s3/md5-invalid.bin", bytes.NewReader(body))
		signRequest(req, body, time.Now(), testS3SKHex())
		req.Header.Set("Content-MD5", hdr)
		rec = httptest.NewRecorder()
		f.svc.Handler(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("非法 Content-MD5=%q 应 400, got %d", hdr, rec.Code)
		}
		if f.exists("user/md5-invalid.bin") {
			t.Fatalf("非法 Content-MD5=%q 不得落盘", hdr)
		}
	}
}

// TestUploadPart_ContentMD5 锁定 UploadPart 的 Content-MD5 校验：
// 错误摘要 ⇒ 400 且不生成 part；正确摘要 ⇒ 200 且 part 可用。
func TestUploadPart_ContentMD5(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	uploadID := f.initiate("md5-part.bin")
	part := []byte("part-content-md5")

	putPart := func(body []byte, hdr string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, "/s3/md5-part.bin?partNumber=1&uploadId="+uploadID, bytes.NewReader(body))
		signRequest(req, body, time.Now(), testS3SKHex())
		if hdr != "" {
			req.Header.Set("Content-MD5", hdr)
		}
		rec := httptest.NewRecorder()
		f.svc.Handler(rec, req)
		return rec
	}

	rec := putPart(part, contentMD5([]byte("different")))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("part 摘要不匹配应 400, got %d", rec.Code)
	}
	if f.exists(f.partRel(uploadID, 1)) {
		t.Fatal("失败 part 不得落盘")
	}
	rec = putPart(part, "!!!bad")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("part 非法 Content-MD5 应 400, got %d", rec.Code)
	}
	if f.exists(f.partRel(uploadID, 1)) {
		t.Fatal("非法摘要失败 part 不得落盘")
	}
	rec = putPart(part, contentMD5(part))
	if rec.Code != http.StatusOK {
		t.Fatalf("part 正确摘要应 200, got %d body=%q", rec.Code, rec.Body.String())
	}
	if !f.exists(f.partRel(uploadID, 1)) {
		t.Fatal("正确摘要 part 应落盘")
	}
}
