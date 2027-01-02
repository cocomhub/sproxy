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

// TestListObjects_MaxKeysZeroReturnsEmptyNonTruncated 显式 max-keys=0 必须返回空页
// （MaxKeys=0 / KeyCount=0 / IsTruncated=false 且无续页 token），不得回落默认 1000。
func TestListObjects_MaxKeysZeroReturnsEmptyNonTruncated(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	f.writeUserFile("a.txt", []byte("a"))
	f.writeUserFile("dir/b.txt", []byte("b"))

	check := func(label, body string) {
		t.Helper()
		for _, want := range []string{
			"<KeyCount>0</KeyCount>",
			"<MaxKeys>0</MaxKeys>",
			"<IsTruncated>false</IsTruncated>",
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("%s 响应缺 %q: %s", label, want, body)
			}
		}
		for _, bad := range []string{"<Key>", "<CommonPrefixes>", "<NextContinuationToken>", "<NextMarker>"} {
			if strings.Contains(body, bad) {
				t.Fatalf("%s 响应不应含 %q: %s", label, bad, body)
			}
		}
	}

	rec := f.do(http.MethodGet, "/s3/?list-type=2&max-keys=0", nil, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("v2 max-keys=0 应 200，got %d body=%s", rec.Code, rec.Body.String())
	}
	check("v2", rec.Body.String())

	req := httptest.NewRequest(http.MethodGet, "/s3/?max-keys=0", nil)
	signRequest(req, nil, time.Now(), testS3SKHex())
	v1rec := httptest.NewRecorder()
	f.svc.s3ListObjectsV2(v1rec, req)
	if v1rec.Code != http.StatusOK {
		t.Fatalf("v1 max-keys=0 应 200，got %d body=%s", v1rec.Code, v1rec.Body.String())
	}
	check("v1", v1rec.Body.String())
}
