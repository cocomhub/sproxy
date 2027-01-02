// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestListObjects_InvalidEncodingTypeRejected encoding-type 只支持 url（空=不编码）；
// 未知/大小写不符的值必须 400，不得静默原样返回且回显该值（客户端会误以为已编码）。
func TestListObjects_InvalidEncodingTypeRejected(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	f.writeUserFile("a b.txt", []byte("x"))

	for _, raw := range []string{"foo", "URL", "xml", "base64"} {
		rec := f.do(http.MethodGet, "/s3/?list-type=2&encoding-type="+raw, nil, true)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("v2 encoding-type=%q 应 400，got %d body=%s", raw, rec.Code, rec.Body.String())
		}
		req := httptest.NewRequest(http.MethodGet, "/s3/?encoding-type="+raw, nil)
		signRequest(req, nil, time.Now(), testS3SKHex())
		v1rec := httptest.NewRecorder()
		f.svc.s3ListObjectsV2(v1rec, req)
		if v1rec.Code != http.StatusBadRequest {
			t.Fatalf("v1 encoding-type=%q 应 400，got %d body=%s", raw, v1rec.Code, v1rec.Body.String())
		}
	}
	// 合法 url 仍正常编码（零回归）。
	rec := f.do(http.MethodGet, "/s3/?list-type=2&encoding-type=url", nil, true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<Key>a%20b.txt</Key>") {
		t.Fatalf("encoding-type=url 应 200 且编码键，got %d body=%s", rec.Code, rec.Body.String())
	}
}
