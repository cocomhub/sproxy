// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package chunkrepair

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

type repairErrAtEOFReader struct {
	data   string
	served bool
}

func (r *repairErrAtEOFReader) Read(p []byte) (int, error) {
	if r.served {
		return 0, errors.New("body checksum mismatch")
	}
	r.served = true
	return copy(p, r.data), nil
}
func (r *repairErrAtEOFReader) Close() error { return nil }

// TestChunkRepairHandler_StrictBody 销毁性修复入口必须严格解析并读至 EOF：
// 未知字段/尾随内容/bodyValidator EOF 失败 ⇒ 400 且不得调用修复后端。
func TestChunkRepairHandler_StrictBody(t *testing.T) {
	t.Parallel()
	valid := `{"path":"jav/a/x.mp4","source":"/tmp/x","dry_run":true}`
	cases := []struct{ name, body string }{
		{"unknown_field", `{"path":"jav/a/x.mp4","source":"/tmp/x","dry_run":true,"typo":1}`},
		{"trailing_json", valid + `{"path":"other"}`},
		{"trailing_garbage", valid + `garbage`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rep := &fakeRepairer{}
			h := newRepairTestHandlers(t, &fakeBackendWithRepair{fakeRepairer: rep})
			rec := postRepair(h, c.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s：status=%d want 400 body=%s", c.name, rec.Code, rec.Body.String())
			}
			if rep.calls != 0 {
				t.Fatalf("%s：非法请求体不得调用修复后端（calls=%d）", c.name, rep.calls)
			}
		})
	}
	t.Run("body_validator_eof_error", func(t *testing.T) {
		rep := &fakeRepairer{}
		h := newRepairTestHandlers(t, &fakeBackendWithRepair{fakeRepairer: rep})
		req := httptest.NewRequest(http.MethodPost, "/api/volumes/v1/repair-chunks", nil)
		req.SetPathValue("name", "v1")
		req.Body = &repairErrAtEOFReader{data: valid}
		rec := httptest.NewRecorder()
		h.ChunkRepairHandler(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bodyValidator EOF 失败必须 400，got %d body=%s", rec.Code, rec.Body.String())
		}
		if rep.calls != 0 {
			t.Fatalf("bodyValidator 失败不得调用修复后端（calls=%d）", rep.calls)
		}
	})
}
