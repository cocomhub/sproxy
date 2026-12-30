// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package metaaudit

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type errAtEOFReader struct {
	data   []byte
	served bool
}

func (r *errAtEOFReader) Read(p []byte) (int, error) {
	if r.served {
		return 0, errors.New("body checksum mismatch")
	}
	r.served = true
	return copy(p, r.data), nil
}
func (r *errAtEOFReader) Close() error { return nil }

// TestDecodeReclaimRequest_StrictBody 锁定回收请求体解析（销毁性写模式入口）：
//   - 空体仍允许（默认 dry-run）；
//   - 未知字段 / 畸形 JSON / 尾随内容 / bodyValidator EOF 失败一律 400，不得静默退回默认 dry-run 或放行。
func TestDecodeReclaimRequest_StrictBody(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, body string }{
		{"unknown_field", `{"dry_run":true,"typo":1}`},
		{"malformed", `{bad`},
		{"trailing_json", `{"dry_run":true}{"dry_run":false}`},
		{"trailing_garbage", `{"dry_run":true}garbage`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/volumes/v1/reclaim-stray", strings.NewReader(c.body))
			if _, _, ok := decodeReclaimRequest(rec, req, "backup_dir 必填"); ok {
				t.Fatalf("%s：非法请求体必须拒绝", c.name)
			}
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s：status=%d want 400", c.name, rec.Code)
			}
		})
	}
	t.Run("empty_body_is_dry_run", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/volumes/v1/reclaim-stray", strings.NewReader(""))
		_, dry, ok := decodeReclaimRequest(rec, req, "backup_dir 必填")
		if !ok || !dry {
			t.Fatalf("空体应允许且默认 dry-run，got ok=%v dry=%v code=%d", ok, dry, rec.Code)
		}
	})
	t.Run("body_validator_eof_error", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/volumes/v1/reclaim-stray", nil)
		req.Body = &errAtEOFReader{data: []byte(`{"dry_run":true}`)}
		if _, _, ok := decodeReclaimRequest(rec, req, "backup_dir 必填"); ok {
			t.Fatal("bodyValidator 在 EOF 报错时必须拒绝（不得只 Decode 不读至 EOF）")
		}
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status=%d want 400", rec.Code)
		}
	})
}
