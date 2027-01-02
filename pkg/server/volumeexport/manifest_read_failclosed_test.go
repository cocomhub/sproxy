// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumeexport

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestHandleImport_UnreadableManifestRejectsAllFiles 锁定 manifest 存在但读取失败
// （超声明上限/截断）必须和畸形 JSON 同口径 fail-closed：旧实现只把 scanErr 记进 errors，
// manifestRaw 留空 ⇒ haveManifest=false，继续把已收集条目当「无清单」导入并 success=true。
func TestHandleImport_UnreadableManifestRejectsAllFiles(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: "user/a.txt", Mode: 0o644, Size: 5, Typeflag: tar.TypeReg}); err != nil {
		t.Fatalf("WriteHeader(a): %v", err)
	}
	if _, err := tw.Write([]byte("alpha")); err != nil {
		t.Fatalf("Write(a): %v", err)
	}
	// 声明超上限 manifest 且不提供 body（读取必然失败/截断）。
	if err := tw.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0o644, Size: maxImportManifestBytes + 1, Typeflag: tar.TypeReg}); err != nil {
		t.Fatalf("WriteHeader(manifest): %v", err)
	}

	f := newFixture(t)
	rec := httptest.NewRecorder()
	f.svc.HandleImport(rec, req(http.MethodPost, "/api/volumes/import", "alice", bytes.NewReader(buf.Bytes())))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var res ImportResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("解析导入响应: %v body=%s", err, rec.Body.String())
	}
	if res.Success || res.Imported != 0 {
		t.Fatalf("manifest 读取失败必须 fail-closed 不导入: %+v", res)
	}
	if !strings.Contains(strings.Join(res.Errors, "\n"), "manifest") {
		t.Fatalf("errors 应包含 manifest 失败原因: %v", res.Errors)
	}
	if _, serr := os.Stat(filepath.Join(f.dir, "alice", "user", "a.txt")); !os.IsNotExist(serr) {
		t.Fatalf("manifest 不可读时不得写入目标文件: %v", serr)
	}
}
