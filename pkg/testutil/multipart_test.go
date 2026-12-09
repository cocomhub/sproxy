// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package testutil

import (
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestUploadMultipart 钉住两端共享的上传契约：字段名必须是 `file`、
// Content-Type 必须是 multipart 且带 boundary、附加头原样透传、响应体原样返回。
func TestUploadMultipart(t *testing.T) {
	t.Parallel()

	var gotField, gotBody, gotChecksum, gotCType string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCType = r.Header.Get("Content-Type")
		gotChecksum = r.Header.Get("X-File-Checksum")
		mt, params, err := mime.ParseMediaType(gotCType)
		if err != nil || mt != "multipart/form-data" {
			t.Errorf("Content-Type = %q", gotCType)
		}
		mr := multipart.NewReader(r.Body, params["boundary"])
		f, ferr := mr.NextPart()
		if ferr != nil {
			t.Errorf("NextPart: %v", ferr)
			return
		}
		gotField = f.FormName()
		b, _ := io.ReadAll(f)
		gotBody = string(b)
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write([]byte("ok-body"))
	}))
	defer srv.Close()

	status, respBody := UploadMultipart(t, srv.Client(), srv.URL, "a.txt", []byte("payload"), map[string]string{
		"X-File-Checksum": "abc123",
	})
	if status != http.StatusTeapot {
		t.Fatalf("status = %d，want 418（响应码必须原样返回）", status)
	}
	if string(respBody) != "ok-body" {
		t.Fatalf("respBody = %q", respBody)
	}
	if gotField != "file" {
		t.Fatalf("表单字段名 = %q，want %q（服务端只认 file）", gotField, "file")
	}
	if gotBody != "payload" {
		t.Fatalf("body = %q", gotBody)
	}
	if gotChecksum != "abc123" {
		t.Fatalf("附加头未透传: %q", gotChecksum)
	}
	if !strings.Contains(gotCType, "boundary=") {
		t.Fatalf("Content-Type 缺 boundary: %q", gotCType)
	}
}
