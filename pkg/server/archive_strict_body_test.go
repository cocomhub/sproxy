// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/archive"
)

type archiveErrAtEOFReader struct {
	data   string
	served bool
}

func (r *archiveErrAtEOFReader) Read(p []byte) (int, error) {
	if r.served {
		return 0, errors.New("body checksum mismatch")
	}
	r.served = true
	return copy(p, r.data), nil
}
func (r *archiveErrAtEOFReader) Close() error { return nil }

// TestArchiveDecodeBody_Strict 归档请求体必须严格解析并读至 EOF：
// 未知字段/尾随内容/bodyValidator 失败 ⇒ 400（不开始流式归档）。
func TestArchiveDecodeBody_Strict(t *testing.T) {
	t.Parallel()
	const valid = `{"files":["a.txt"]}`
	cases := []struct{ name, body string }{
		{"unknown_field", `{"files":["a.txt"],"typo":1}`},
		{"trailing_json", valid + `{"files":["b.txt"]}`},
		{"trailing_garbage", valid + `garbage`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/archive", strings.NewReader(c.body))
			if _, ok := archive.DecodeArchiveBody(rec, req); ok {
				t.Fatalf("%s：非法请求体必须拒绝", c.name)
			}
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s：status=%d want 400", c.name, rec.Code)
			}
		})
	}
	t.Run("body_validator_eof_error", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/archive", nil)
		req.Body = &archiveErrAtEOFReader{data: valid}
		if _, ok := archive.DecodeArchiveBody(rec, req); ok {
			t.Fatal("bodyValidator EOF 失败必须拒绝")
		}
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status=%d want 400", rec.Code)
		}
	})
}
