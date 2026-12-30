// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

// TestPutObject_IfNoneMatchUnknownETagFailsClosed 目标对象存在但没有 s3_etag sidecar 时，
// If-None-Match 带具体 ETag 无法证明「不匹配」⇒ 必须 fail-closed 412（与 If-Match 同口径），
// 不能在无法判定时静默覆盖并发写入。
func TestPutObject_IfNoneMatchUnknownETagFailsClosed(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	f.writeUserFile("obj.txt", []byte("old-content")) // 无 s3_etag sidecar
	body := []byte("new-content")
	req := httptest.NewRequest(http.MethodPut, "/s3/obj.txt", bytes.NewReader(body))
	req.Header.Set("If-None-Match", `"deadbeefdeadbeefdeadbeefdeadbeef"`)
	signRequest(req, body, time.Now(), testS3SKHex())
	rec := httptest.NewRecorder()
	f.svc.Handler(rec, req)
	if rec.Code != http.StatusPreconditionFailed {
		t.Fatalf("状态 = %d，want 412（cannot prove ETag mismatch; body=%s）", rec.Code, rec.Body.String())
	}
	abs, ok := f.root.Abs("user/obj.txt")
	if !ok {
		t.Fatal("Abs")
	}
	got, err := os.ReadFile(abs)
	if err != nil {
		t.Fatalf("读取原文件: %v", err)
	}
	if string(got) != "old-content" {
		t.Fatalf("412 不得覆盖既有对象，got %q", got)
	}
}
