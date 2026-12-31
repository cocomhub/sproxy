// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestFilesJSONEndpoints_StrictRequestBodies 锁定分块 init/complete 与批量删除/重命名的
// 请求体严格解析：未知字段/尾部多余 JSON 不得静默忽略（拼写错误会悄悄改变上传/删除/改名语义）。
func TestFilesJSONEndpoints_StrictRequestBodies(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		body string
	}{
		{"unknown_field", ""},
		{"trailing_json", ""},
	}
	for _, tc := range cases {
		t.Run("UploadInit_"+tc.name, func(t *testing.T) {
			t.Parallel()
			env := newChunkedTestEnv(t)
			h := env.handlers(4)
			sum := sha256Hex([]byte("1234"))
			base := fmt.Sprintf(`{"upload_id":"strict-1","filename":"strict.bin","total_size":4,"chunk_size":4,"total_chunks":1,"file_checksum":"%s","file_mod_time":0}`, sum)
			body := base[:len(base)-1] + `,"bogus":1}`
			if tc.name != "unknown_field" {
				body = base + `{"x":1}`
			}
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/upload/init", strings.NewReader(body))
			req.Header.Set(headerContentType, "application/json")
			h.UploadInit(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("UploadInit %s: status=%d want 400 body=%s", tc.name, rec.Code, rec.Body.String())
			}
		})
		t.Run("UploadComplete_"+tc.name, func(t *testing.T) {
			t.Parallel()
			env := newChunkedTestEnv(t)
			h := env.handlers(4)
			body := `{"upload_id":"nope","bogus":1}`
			if tc.name != "unknown_field" {
				body = `{"upload_id":"nope"}{"x":1}`
			}
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/upload/complete", strings.NewReader(body))
			req.Header.Set(headerContentType, "application/json")
			h.UploadComplete(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("UploadComplete %s: status=%d want 400 body=%s", tc.name, rec.Code, rec.Body.String())
			}
		})
	}
	for _, tc := range cases {
		t.Run("BatchDelete_"+tc.name, func(t *testing.T) {
			t.Parallel()
			env := newDirsEnv(t)
			env.enableWriteDefaults()
			body := `{"files":[{"filename":"missing.txt","checksum":"x"}],"bogus":1}`
			if tc.name != "unknown_field" {
				body = `{"files":[{"filename":"missing.txt","checksum":"x"}]}{"x":1}`
			}
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/batch/delete", strings.NewReader(body))
			req.Header.Set(headerContentType, "application/json")
			req.Header.Set("X-Test-Actor", "alice")
			env.svc.BatchDelete(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("BatchDelete %s: status=%d want 400 body=%s", tc.name, rec.Code, rec.Body.String())
			}
		})
		t.Run("BatchRename_"+tc.name, func(t *testing.T) {
			t.Parallel()
			env := newDirsEnv(t)
			env.enableWriteDefaults()
			body := `{"operations":[{"from":"missing.txt","to":"new.txt","checksum":"x"}],"bogus":1}`
			if tc.name != "unknown_field" {
				body = `{"operations":[{"from":"missing.txt","to":"new.txt","checksum":"x"}]}{"x":1}`
			}
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/batch/rename", strings.NewReader(body))
			req.Header.Set(headerContentType, "application/json")
			req.Header.Set("X-Test-Actor", "alice")
			env.svc.BatchRename(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("BatchRename %s: status=%d want 400 body=%s", tc.name, rec.Code, rec.Body.String())
			}
		})
	}
}
