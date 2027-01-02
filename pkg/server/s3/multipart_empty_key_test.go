// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"net/http"
	"testing"
)

// TestMultipartEmptyKeyRejected 锁定分块上传的 key 必填：默认桶根 `/s3/?uploads` 与
// 斜杠形式 `/s3//?uploads` 都不得创建空键幽灵会话（S3 对象键不可为空；否则只能靠 24h
// 清扫回收，且与桶级请求语义混淆）。
func TestMultipartEmptyKeyRejected(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	for _, target := range []string{"/s3/?uploads", "/s3//?uploads"} {
		rec := f.do(http.MethodPost, target, nil, true)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("空 key init %s 应 400，得到 %d body=%s", target, rec.Code, rec.Body.String())
		}
	}
}
