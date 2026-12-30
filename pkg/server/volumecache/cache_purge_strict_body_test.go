// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumecache

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestDecodeCachePurgeRequest_StrictBody 锁定清空缓存请求体校验：
//   - 未知字段不得静默忽略；
//   - 尾部多余 JSON/垃圾不得忽略；
//   - 必须读到 EOF 触发 SproxySig bodyValidator 的哈希校验（否则篡改被放行）。
func TestDecodeCachePurgeRequest_StrictBody(t *testing.T) {
	t.Parallel()
	valid := `{"volume":"ext","path":"dir","force":true}`
	cases := []struct{ name, body string }{
		{"unknown_field", `{"volume":"ext","typo":1}`},
		{"trailing_json", valid + `{"volume":"other"}`},
		{"trailing_garbage", valid + `garbage`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/cache/purge", strings.NewReader(c.body))
			if _, ok := decodeCachePurgeRequest(rec, req); ok {
				t.Fatalf("%s：非法请求体必须拒绝", c.name)
			}
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s：status=%d, want 400", c.name, rec.Code)
			}
		})
	}
	t.Run("body_validator_eof_error", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/cache/purge", nil)
		req.Body = &errAfterJSONReader{data: []byte(valid)}
		if _, ok := decodeCachePurgeRequest(rec, req); ok {
			t.Fatal("bodyValidator 在 EOF 报错时必须拒绝（不得只 Decode 不读到 EOF）")
		}
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status=%d, want 400", rec.Code)
		}
	})
}
