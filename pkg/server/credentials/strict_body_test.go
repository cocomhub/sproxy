// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package credentials

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type credErrAtEOFReader struct {
	data   string
	served bool
}

func (r *credErrAtEOFReader) Read(p []byte) (int, error) {
	if r.served {
		return 0, errors.New("body checksum mismatch")
	}
	r.served = true
	return copy(p, r.data), nil
}
func (r *credErrAtEOFReader) Close() error { return nil }

// TestDecodeCredentialBody_Strict 凭据变更入口必须严格解析并读至 EOF：
// 未知字段/尾随内容/bodyValidator 失败 ⇒ 400，且不继续执行变更。
func TestDecodeCredentialBody_Strict(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, body string }{
		{"unknown_field", `{"confirm":"AK-X","typo":1}`},
		{"trailing_json", `{"confirm":"AK-X"}{"confirm":"AK-Y"}`},
		{"trailing_garbage", `{"confirm":"AK-X"}garbage`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/credentials/AK-X", strings.NewReader(c.body))
			var dst struct {
				Confirm string `json:"confirm"`
			}
			if decodeCredentialBody(rec, req, &dst, false) {
				t.Fatalf("%s：非法请求体必须拒绝", c.name)
			}
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s：status=%d want 400", c.name, rec.Code)
			}
		})
	}
	t.Run("body_validator_eof_error", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/credentials/AK-X", nil)
		req.Body = &credErrAtEOFReader{data: `{"confirm":"AK-X"}`}
		var dst struct {
			Confirm string `json:"confirm"`
		}
		if decodeCredentialBody(rec, req, &dst, false) {
			t.Fatal("bodyValidator EOF 失败必须拒绝")
		}
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status=%d want 400", rec.Code)
		}
	})
	t.Run("empty_allowed", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/credentials/AK-X", nil)
		var dst struct {
			Until string `json:"until"`
		}
		if !decodeCredentialBody(rec, req, &dst, true) {
			t.Fatalf("allowEmpty=true 时空体应允许，code=%d", rec.Code)
		}
	})
}
