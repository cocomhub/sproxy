// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// newNamedBucketFixture 在夹具上装配一个命名桶卷 "main"（S3 bucket = 已装配卷名）。
func newNamedBucketFixture(t *testing.T) *testFixture {
	t.Helper()
	f := newTestFixture(t)
	volDir := t.TempDir()
	volRoot, err := storage.OpenRoot(volDir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = volRoot.Close() })
	set := registry.NewSet(
		[]volume.Volume{{Name: "main", RootDir: volDir}},
		map[string]*storage.Root{"main": volRoot},
		nil, map[string]*quota.Pool{"main": quota.NewPool(0)}, "main",
	)
	t.Cleanup(func() { _ = set.Close() })
	f.svc.d.Volumes = set
	return f
}

// TestMultipartInitiateComplete_BucketName 锁定命名桶下 Initiate / Complete 响应的 `<Bucket>`
// 必须是请求桶名（此前 initiate 硬编码 `default`、complete 完全缺失）。
func TestMultipartInitiateComplete_BucketName(t *testing.T) {
	t.Parallel()
	f := newNamedBucketFixture(t)
	req := httptest.NewRequest(http.MethodPost, "/s3/main/mp-bucket.bin?uploads", nil)
	signRequest(req, nil, time.Now(), testS3SKHex())
	rec := f.doRequest(req)
	if rec.Code != http.StatusOK {
		t.Fatalf("init = %d body=%q", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "<Bucket>main</Bucket>") {
		t.Fatalf("init 响应 Bucket 应为 main（不是硬编码 default）: %q", body)
	}
	uploadID := extractXMLTag(t, body, "UploadId")
	if uploadID == "" {
		t.Fatalf("init 响应缺 UploadId: %q", body)
	}
	part := []byte("bucket-name-part")
	preq := httptest.NewRequest(http.MethodPut, "/s3/main/mp-bucket.bin?partNumber=1&uploadId="+uploadID, bytes.NewReader(part))
	signRequest(preq, part, time.Now(), testS3SKHex())
	prec := f.doRequest(preq)
	if prec.Code != http.StatusOK {
		t.Fatalf("part = %d body=%q", prec.Code, prec.Body.String())
	}
	etag := prec.Header().Get("ETag")
	complete := []byte(completePartsXML([]CompletePart{{PartNumber: 1, ETag: etag}}))
	creq := httptest.NewRequest(http.MethodPost, "/s3/main/mp-bucket.bin?uploadId="+uploadID, bytes.NewReader(complete))
	signRequest(creq, complete, time.Now(), testS3SKHex())
	crec := f.doRequest(creq)
	if crec.Code != http.StatusOK {
		t.Fatalf("complete = %d body=%q", crec.Code, crec.Body.String())
	}
	cbody := crec.Body.String()
	if !strings.Contains(cbody, "<Bucket>main</Bucket>") || !strings.Contains(cbody, "<Key>mp-bucket.bin</Key>") {
		t.Fatalf("complete 响应应含 Bucket=main 与 Key: %q", cbody)
	}
}

// TestNilMetaPolicyNoPanic 锁定 Deps.Meta 的文档契约「nil = 不校验零回归」：
// 缺失 MetaPolicy 时 GET / 条件创建 PUT / multipart complete 均不得空指针 panic。
func TestNilMetaPolicyNoPanic(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	f.svc.d.Meta = nil
	if rec := f.do(http.MethodPut, "/s3/nilmeta.bin", []byte("hello"), true); rec.Code != http.StatusCreated {
		t.Fatalf("PUT = %d body=%q", rec.Code, rec.Body.String())
	}
	if rec := f.do(http.MethodGet, "/s3/nilmeta.bin", nil, true); rec.Code != http.StatusOK || rec.Body.String() != "hello" {
		t.Fatalf("GET = %d body=%q", rec.Code, rec.Body.String())
	}
	if rec := f.doWithHeader(http.MethodPut, "/s3/nilmeta.bin", []byte("x"), true, "If-None-Match", "*"); rec.Code != http.StatusPreconditionFailed {
		t.Fatalf("exclusive PUT 已存在 = %d want 412", rec.Code)
	}
	// 新 key 的条件创建（走 writeObjectWithMeta 的 exclusive 分支）
	if rec := f.doWithHeader(http.MethodPut, "/s3/nilmeta2.bin", []byte("x"), true, "If-None-Match", "*"); rec.Code != http.StatusCreated {
		t.Fatalf("exclusive PUT 新 key = %d body=%q", rec.Code, rec.Body.String())
	}
	up := f.initiate("nilmeta-mp.bin")
	if rec := f.putPart("nilmeta-mp.bin", up, 1, []byte("abc")); rec.Code != http.StatusOK {
		t.Fatalf("part = %d", rec.Code)
	}
	if rec := f.complete("nilmeta-mp.bin", up, []CompletePart{{PartNumber: 1, ETag: md5Hex([]byte("abc"))}}); rec.Code != http.StatusOK {
		t.Fatalf("complete = %d body=%q", rec.Code, rec.Body.String())
	}
}

// doRequest 用 httptest Recorder 直调 Service.Handler。
func (f *testFixture) doRequest(req *http.Request) *httptest.ResponseRecorder {
	f.t.Helper()
	rec := httptest.NewRecorder()
	f.svc.Handler(rec, req)
	return rec
}
