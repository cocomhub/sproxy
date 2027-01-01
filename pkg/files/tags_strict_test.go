// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type errAfterTagsJSONReader struct {
	data   string
	served bool
}

func (r *errAfterTagsJSONReader) Close() error { return nil }

func (r *errAfterTagsJSONReader) Read(p []byte) (int, error) {
	if r.served {
		return 0, errors.New("body checksum mismatch")
	}
	r.served = true
	return copy(p, r.data), nil
}

func doTagsRaw(env *dirsEnv, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/tags", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Test-Actor", "alice")
	rec := httptest.NewRecorder()
	env.svc.Tags(rec, req)
	return rec
}

// TestTagsBody_StrictAndVerifyEOF 锁定批量打标 body：未知字段/尾部多余内容 400，
// 且正常解析后的 body 也必须读到 EOF 触发 bodyValidator 哈希校验（旧实现成功路径既不严格
// 也不 Drain，尾随/篡改被静默接受并真的写入标签）。
func TestTagsBody_StrictAndVerifyEOF(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()
	env.upload(t, "alice", "a.txt", []byte("x"), sha256Hex([]byte("x")), 0)
	for _, tc := range []struct{ name, body string }{
		{"unknown_field", `{"files":["a.txt"],"tags":["t"],"bogus":1}`},
		{"trailing_json", `{"files":["a.txt"],"tags":["t"]}{"x":1}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := doTagsRaw(env, tc.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s: status=%d want 400 body=%s", tc.name, rec.Code, rec.Body.String())
			}
		})
	}
	t.Run("body_validator_eof_error", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/tags", nil)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Test-Actor", "alice")
		req.Body = &errAfterTagsJSONReader{data: `{"files":["a.txt"],"tags":["t"]}`}
		rec := httptest.NewRecorder()
		env.svc.Tags(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bodyValidator EOF 失败必须 400，got %d body=%s", rec.Code, rec.Body.String())
		}
	})
}
