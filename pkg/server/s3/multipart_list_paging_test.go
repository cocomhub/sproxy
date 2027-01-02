// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"net/http"
	"testing"
)

// TestMultipartList_InvalidPagingRejected 锁定分块列举端点的显式非法分页参数：
// ListParts 的 max-parts / part-number-marker 与 ListMultipartUploads 的 max-uploads
// 非整数/负数必须 400，不得静默回落默认（否则假分页）。
func TestMultipartList_InvalidPagingRejected(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	id := f.initiate("EXAMPLE-mpl.bin")
	cases := []string{
		"/s3/EXAMPLE-mpl.bin?uploadId=" + id + "&max-parts=abc",
		"/s3/EXAMPLE-mpl.bin?uploadId=" + id + "&max-parts=-1",
		"/s3/EXAMPLE-mpl.bin?uploadId=" + id + "&part-number-marker=abc",
		"/s3/EXAMPLE-mpl.bin?uploadId=" + id + "&part-number-marker=-1",
		"/s3/?uploads&max-uploads=abc",
		"/s3/?uploads&max-uploads=-1",
	}
	for _, target := range cases {
		rec := f.do(http.MethodGet, target, nil, true)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("非法分页参数 %s 应 400，得到 %d body=%s", target, rec.Code, rec.Body.String())
		}
	}
}
