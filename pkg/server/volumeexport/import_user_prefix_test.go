// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumeexport

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// TestHandleImport_RejectsEntriesOutsideUserPrefix 导入 tar 与 export 产物同构：文件条目
// 必须位于 user/ 下；其它前缀（如 meta/x.txt）应跳过并在错误中说明，不得被静默映射进
// 用户桶（否则 tar 内的内部布局路径被当成用户文件落盘）。
func TestHandleImport_RejectsEntriesOutsideUserPrefix(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if err := os.MkdirAll(filepath.Join(f.dir, "alice", "user"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	body := buildTarBytes(t, map[string]string{
		"meta/x.txt":  "should-be-rejected",
		"user/ok.txt": "ok",
		"user":        "no-slash",
		"user/a/../b": "dotdot",
	})
	rec := httptest.NewRecorder()
	f.svc.HandleImport(rec, req(http.MethodPost, "/api/volumes/import?volume=main", "alice", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d want 200（body=%s）", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(f.dir, "alice", "user", "meta", "x.txt")); err == nil {
		t.Fatal("非 user/ 前缀条目不得映射写入用户桶")
	}
	if _, err := os.Stat(filepath.Join(f.dir, "alice", "user", "ok.txt")); err != nil {
		t.Fatalf("合法 user/ok.txt 应导入成功: %v", err)
	}
	var res ImportResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("解析响应: %v", err)
	}
	if res.Imported != 1 || res.Skipped != 3 {
		t.Fatalf("期望 imported=1 skipped=3，得到 %+v", res)
	}
	if len(res.Errors) != 3 {
		t.Fatalf("非 user/ 前缀条目应各留错误原因，got %v", res.Errors)
	}
}
