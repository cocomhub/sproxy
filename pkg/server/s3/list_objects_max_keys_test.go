// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"net/http"
	"testing"
)

// TestListObjectsV2_InvalidMaxKeysRejected 锁定显式非法 max-keys 不得静默回落默认 1000：
// 非整数/负数应 400（否则 `max-keys=abc/-1` 被当默认全量，客户端误判分页/限流参数已生效）。
func TestListObjectsV2_InvalidMaxKeysRejected(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	f.writeUserFile("a.txt", []byte("a"))
	for _, raw := range []string{"abc", "-1"} {
		rec := f.do(http.MethodGet, "/s3/?list-type=2&max-keys="+raw, nil, true)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("max-keys=%q 应 400，得到 %d body=%s", raw, rec.Code, rec.Body.String())
		}
	}
}
