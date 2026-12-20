// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"encoding/xml"
	"net/http"
	"testing"
)

func TestCopyObject_PropagatesSourceETag(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	put := f.do(http.MethodPut, "/s3/src-etag.bin", []byte("copy-etag-body"), true)
	if put.Code != http.StatusCreated {
		t.Fatalf("source PUT = %d body=%s", put.Code, put.Body.String())
	}
	srcETag := put.Header().Get("ETag")
	if srcETag == "" {
		t.Fatal("source PUT should set ETag")
	}

	rec := f.copyObject("dst-etag.bin", "/src-etag.bin")
	if rec.Code != http.StatusOK {
		t.Fatalf("CopyObject = %d body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		ETag string `xml:"ETag"`
	}
	if err := xml.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("parse CopyObjectResult: %v body=%q", err, rec.Body.String())
	}
	if out.ETag != srcETag {
		t.Fatalf("CopyObject ETag=%q want source %q", out.ETag, srcETag)
	}

	head := f.do(http.MethodHead, "/s3/dst-etag.bin", nil, true)
	if head.Code != http.StatusOK || head.Header().Get("ETag") != srcETag {
		t.Fatalf("copied HEAD status=%d ETag=%q want %q", head.Code, head.Header().Get("ETag"), srcETag)
	}

	get := f.doWithHeader(http.MethodGet, "/s3/dst-etag.bin", nil, true, "If-None-Match", srcETag)
	if get.Code != http.StatusNotModified {
		t.Fatalf("copied object conditional GET status=%d want 304", get.Code)
	}
}
