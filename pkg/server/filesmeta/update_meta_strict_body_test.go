// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package filesmeta

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type metaErrAtEOFReader struct {
	data   string
	served bool
}

func (r *metaErrAtEOFReader) Read(p []byte) (int, error) {
	if r.served {
		return 0, errors.New("body checksum mismatch")
	}
	r.served = true
	return copy(p, r.data), nil
}
func (r *metaErrAtEOFReader) Close() error { return nil }

// TestHandleUpdateMeta_StrictBody 元数据写入口必须严格解析并读至 EOF：
// 未知字段/尾随内容/bodyValidator EOF 失败 ⇒ 400 且不调用 UpdateMeta。
func TestHandleUpdateMeta_StrictBody(t *testing.T) {
	t.Parallel()
	const valid = `{"extra":{"code":"MOVIE-001"}}`
	cases := []struct{ name, body string }{
		{"unknown_field", `{"extra":{"code":"MOVIE-001"},"typo":1}`},
		{"trailing_json", valid + `{"extra":{"code":"OTHER"}}`},
		{"trailing_garbage", valid + `garbage`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			svc := &fakeMetaService{}
			h := New(Deps{Files: func() MetaService { return svc }})
			req := httptest.NewRequest(http.MethodPut, "/api/files/meta?filename=n/v.mp4", strings.NewReader(c.body))
			w := httptest.NewRecorder()
			h.HandleUpdateMeta(w, req)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("%s：status=%d want 400 body=%s", c.name, w.Code, w.Body.String())
			}
			if svc.got.RemotePath != "" {
				t.Fatalf("%s：非法请求体不得调用 UpdateMeta", c.name)
			}
		})
	}
	t.Run("body_validator_eof_error", func(t *testing.T) {
		svc := &fakeMetaService{}
		h := New(Deps{Files: func() MetaService { return svc }})
		req := httptest.NewRequest(http.MethodPut, "/api/files/meta?filename=n/v.mp4", nil)
		req.Body = &metaErrAtEOFReader{data: valid}
		w := httptest.NewRecorder()
		h.HandleUpdateMeta(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("bodyValidator EOF 失败必须 400，got %d body=%s", w.Code, w.Body.String())
		}
		if svc.got.RemotePath != "" {
			t.Fatal("bodyValidator 失败不得调用 UpdateMeta")
		}
	})
}
