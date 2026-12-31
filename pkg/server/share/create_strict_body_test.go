// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package share

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type shareErrAtEOFReader struct {
	data   string
	served bool
}

func (r *shareErrAtEOFReader) Read(p []byte) (int, error) {
	if r.served {
		return 0, errors.New("body checksum mismatch")
	}
	r.served = true
	return copy(p, r.data), nil
}
func (r *shareErrAtEOFReader) Close() error { return nil }

// TestParseCreateRequest_StrictBody 创建分享入口必须严格解析并读至 EOF：
// 未知字段/尾随内容/bodyValidator 失败 ⇒ 400（不创建分享）。
func TestParseCreateRequest_StrictBody(t *testing.T) {
	t.Parallel()
	const valid = `{"filename":"EXAMPLE-share.bin","ttl":"24h"}`
	cases := []struct{ name, body string }{
		{"unknown_field", `{"filename":"EXAMPLE-share.bin","typo":1}`},
		{"trailing_json", valid + `{"filename":"other"}`},
		{"trailing_garbage", valid + `garbage`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := &Service{}
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/shares", strings.NewReader(c.body))
			if _, ok := s.parseCreateRequest(rec, req); ok {
				t.Fatalf("%s：非法请求体必须拒绝", c.name)
			}
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s：status=%d want 400", c.name, rec.Code)
			}
		})
	}
	t.Run("body_validator_eof_error", func(t *testing.T) {
		s := &Service{}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/shares", nil)
		req.Body = &shareErrAtEOFReader{data: valid}
		if _, ok := s.parseCreateRequest(rec, req); ok {
			t.Fatal("bodyValidator EOF 失败必须拒绝")
		}
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status=%d want 400", rec.Code)
		}
	})
}
