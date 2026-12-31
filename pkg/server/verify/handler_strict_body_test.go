// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package verify

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

type verifyErrAtEOFReader struct {
	data   string
	served bool
}

func (r *verifyErrAtEOFReader) Read(p []byte) (int, error) {
	if r.served {
		return 0, errors.New("body checksum mismatch")
	}
	r.served = true
	return copy(p, r.data), nil
}
func (r *verifyErrAtEOFReader) Close() error { return nil }

// TestHandleVerify_StrictBody 巡检请求体严格解析并读至 EOF：
// 拼错 volume（未知字段）/ 尾随内容 / bodyValidator 失败 ⇒ 400，不得静默退化为全卷巡检。
func TestHandleVerify_StrictBody(t *testing.T) {
	t.Parallel()
	newSvc := func() *Service {
		return New(Deps{Busy: &atomic.Bool{}, ListTenantIDs: func() []string { return nil }})
	}
	const valid = `{"volume":"v1","force":true}`
	cases := []struct{ name, body string }{
		{"unknown_field_typo", `{"volumne":"v1"}`},
		{"trailing_json", valid + `{"volume":"v2"}`},
		{"trailing_garbage", valid + `garbage`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newSvc()
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/verify", strings.NewReader(c.body))
			s.HandleVerify(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s：status=%d want 400 body=%s", c.name, rec.Code, rec.Body.String())
			}
		})
	}
	t.Run("body_validator_eof_error", func(t *testing.T) {
		s := newSvc()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/verify", nil)
		req.Body = &verifyErrAtEOFReader{data: valid}
		s.HandleVerify(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bodyValidator EOF 失败必须 400，got %d body=%s", rec.Code, rec.Body.String())
		}
	})
}
