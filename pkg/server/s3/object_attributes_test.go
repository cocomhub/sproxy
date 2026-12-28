// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"context"
	"encoding/hex"
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/storage"
)

func (f *testFixture) getAttributes(key, attrs string) *httptest.ResponseRecorder {
	f.t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/s3/"+key+"?attributes", nil)
	signRequest(req, nil, time.Now(), testS3SKHex())
	if attrs != "" {
		req.Header.Set("x-amz-object-attributes", attrs)
	}
	rec := httptest.NewRecorder()
	f.svc.Handler(rec, req)
	return rec
}

func TestGetObjectAttributes_SizeETagStorageClass(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	body := []byte("object-attributes-body")
	put := f.do(http.MethodPut, "/s3/attr-obj.bin", body, true)
	if put.Code != http.StatusCreated {
		t.Fatalf("PUT = %d body=%q", put.Code, put.Body.String())
	}
	etag := put.Header().Get("ETag")

	rec := f.getAttributes("attr-obj.bin", "ETag,ObjectSize,StorageClass,Checksum")
	if rec.Code != http.StatusOK {
		t.Fatalf("GetObjectAttributes = %d body=%q", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Header().Get("Content-Type"), "xml") {
		t.Fatalf("Content-Type=%q want xml", rec.Header().Get("Content-Type"))
	}
	if rec.Header().Get("Last-Modified") == "" {
		t.Fatal("GetObjectAttributes 应返回 Last-Modified 头")
	}
	var out struct {
		XMLName      xml.Name  `xml:"GetObjectAttributesOutput"`
		ETag         string    `xml:"ETag"`
		ObjectSize   int64     `xml:"ObjectSize"`
		StorageClass string    `xml:"StorageClass"`
		Checksum     *struct{} `xml:"Checksum"`
	}
	if err := xml.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("parse attrs xml: %v body=%q", err, rec.Body.String())
	}
	if NormalizeETag(out.ETag) != NormalizeETag(etag) {
		t.Fatalf("ETag=%q want %q", out.ETag, etag)
	}
	if out.ObjectSize != int64(len(body)) {
		t.Fatalf("ObjectSize=%d want %d", out.ObjectSize, len(body))
	}
	if out.StorageClass != "STANDARD" {
		t.Fatalf("StorageClass=%q want STANDARD", out.StorageClass)
	}
	if out.Checksum != nil {
		t.Fatalf("未存 checksum 时不应伪造 Checksum: %q", rec.Body.String())
	}

	// 只请求 ObjectSize：响应只包含被请求字段。
	only := f.getAttributes("attr-obj.bin", "ObjectSize")
	if only.Code != http.StatusOK {
		t.Fatalf("only ObjectSize = %d", only.Code)
	}
	if strings.Contains(only.Body.String(), "<ETag>") || strings.Contains(only.Body.String(), "<StorageClass>") {
		t.Fatalf("未请求字段不应返回: %q", only.Body.String())
	}
}

func TestGetObjectAttributes_Errors(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	if rec := f.getAttributes("missing-attr.bin", "ETag"); rec.Code != http.StatusNotFound {
		t.Fatalf("不存在对象 = %d want 404", rec.Code)
	}
	f.writeUserFile("attr-bad.bin", []byte("x"))
	if rec := f.getAttributes("attr-bad.bin", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("缺 x-amz-object-attributes = %d want 400", rec.Code)
	}
	if rec := f.getAttributes("attr-bad.bin", "ETag,UnknownField"); rec.Code != http.StatusBadRequest {
		t.Fatalf("未知属性 = %d want 400", rec.Code)
	}
}

func TestGetObjectAttributes_MultipartParts(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	key := "attr-mp.bin"
	uploadID := f.initiate(key)
	p1 := []byte("part-one")
	p2 := []byte("part-two")
	r1 := f.putPart(key, uploadID, 1, p1)
	r2 := f.putPart(key, uploadID, 2, p2)
	rec := f.complete(key, uploadID, []CompletePart{
		{PartNumber: 1, ETag: NormalizeETag(r1.Header().Get("ETag"))},
		{PartNumber: 2, ETag: NormalizeETag(r2.Header().Get("ETag"))},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("complete = %d body=%q", rec.Code, rec.Body.String())
	}
	got := f.getAttributes(key, "ETag,ObjectParts")
	if got.Code != http.StatusOK {
		t.Fatalf("multipart attrs = %d body=%q", got.Code, got.Body.String())
	}
	var out struct {
		ETag        string `xml:"ETag"`
		ObjectParts struct {
			TotalPartsCount int  `xml:"TotalPartsCount"`
			IsTruncated     bool `xml:"IsTruncated"`
		} `xml:"ObjectParts"`
	}
	if err := xml.Unmarshal(got.Body.Bytes(), &out); err != nil {
		t.Fatalf("parse attrs: %v", err)
	}
	if out.ObjectParts.TotalPartsCount != 2 || out.ObjectParts.IsTruncated {
		t.Fatalf("ObjectParts=%+v want count=2 truncated=false", out.ObjectParts)
	}
	if NormalizeETag(out.ETag) == "" {
		t.Fatalf("multipart ETag 为空: %q", got.Body.String())
	}
}

// TestGetObjectAttributes_Checksum 请求 Checksum 属性且对象有 sidecar SHA-256 时必须返回
// <Checksum><ChecksumSHA256>…（此前只解析字段、从未输出 ⇒ 永远缺失）。
func TestGetObjectAttributes_Checksum(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	body := []byte("checksum-body")
	if rec := f.do(http.MethodPut, "/s3/attr-cs.bin", body, true); rec.Code != http.StatusCreated {
		t.Fatalf("PUT = %d body=%q", rec.Code, rec.Body.String())
	}
	want := hex.EncodeToString(sha256Bytes(body))
	f.svc.d.MetaChecksum = func(_ context.Context, _ *storage.Root, rel string) (string, error) {
		if rel != "user/attr-cs.bin" {
			t.Fatalf("MetaChecksum rel=%q want user/attr-cs.bin", rel)
		}
		return want, nil
	}
	rec := f.getAttributes("attr-cs.bin", "Checksum")
	if rec.Code != http.StatusOK {
		t.Fatalf("GetObjectAttributes = %d body=%q", rec.Code, rec.Body.String())
	}
	var out struct {
		Checksum struct {
			SHA256 string `xml:"ChecksumSHA256"`
		} `xml:"Checksum"`
	}
	if err := xml.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("parse attrs xml: %v body=%q", err, rec.Body.String())
	}
	if out.Checksum.SHA256 != want {
		t.Fatalf("ChecksumSHA256=%q want %q body=%q", out.Checksum.SHA256, want, rec.Body.String())
	}
}
