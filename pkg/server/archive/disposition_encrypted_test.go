// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package archive

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestHandleArchive_EncryptedMultiFilesDispositionHasAesSuffix 锁定加密归档响应文件名：
// 单文件已带 .aes，多文件也必须带（否则密文被命名成 .tar.gz，客户端误按 gzip 解压失败）。
func TestHandleArchive_EncryptedMultiFilesDispositionHasAesSuffix(t *testing.T) {
	t.Parallel()
	fx := newArchiveFixture(t)
	fx.svc.d.ArchiveKey = func() []byte { return bytes.Repeat([]byte{0x5a}, 32) }
	rec := httptest.NewRecorder()
	fx.svc.HandleArchive(rec, archiveReq(`{"files":["docs/a.txt","docs/b.txt"],"encrypt":true}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	cd := rec.Header().Get("Content-Disposition")
	if !strings.Contains(cd, "docs.tar.gz.aes") {
		t.Fatalf("加密多文件归档 disposition 应带 .aes，got %q", cd)
	}
}
