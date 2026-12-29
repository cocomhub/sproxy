// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"
)

// TestQuota_VersionRestoreEncryptedCommitsPhysical 加密卷上版本恢复必须按物理占用记账
// （与上传路径同口径）：旧实现用版本文件的逻辑明文长度预留/Commit，恢复后 user 桶
// Usage 远低于同内容上传的物理计数（配额虚低，可绕过 owner 配额）。
func TestQuota_VersionRestoreEncryptedCommitsPhysical(t *testing.T) {
	t.Parallel()
	env := newOwnerEnv(t)
	env.setOwnerQuota("alice", 1<<20)
	if err := env.h.tenantFor("alice").Root().SetEncryption(bytes.Repeat([]byte{7}, 32)); err != nil {
		t.Fatalf("SetEncryption: %v", err)
	}
	env.h.cfgPtr.Load().Versioning.Enabled = true

	mux := http.NewServeMux()
	wrap := func(hf http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			r = r.WithContext(authn.WithActor(r.Context(), "alice"))
			hf(w, r)
		}
	}
	mux.HandleFunc("POST /upload", wrap(env.h.ensureFileopsService().Upload))
	mux.HandleFunc("POST /delete", wrap(env.h.ensureFileopsService().Delete))
	mux.HandleFunc("GET /api/versions", wrap(env.h.versionSvc.HandleList))
	mux.HandleFunc("POST /api/versions/restore", wrap(env.h.versionSvc.HandleRestore))

	body60 := []byte(strings.Repeat("a", 60))
	if code, resp := uploadAs(t, mux, "f.txt", body60); code != http.StatusOK {
		t.Fatalf("上传 60 应 200, got %d: %s", code, resp)
	}
	encUsage := env.h.quotaBucketFor("alice", "user").Usage()
	if encUsage <= int64(len(body60)) {
		t.Fatalf("前置：加密卷上传计数应大于逻辑长度（physical=%d logical=%d）", encUsage, len(body60))
	}
	body40 := []byte(strings.Repeat("b", 40))
	if code, resp := uploadAs(t, mux, "f.txt", body40); code != http.StatusOK {
		t.Fatalf("覆盖为 40 应 200, got %d: %s", code, resp)
	}
	delReq := httptest.NewRequest("POST", "/delete?filename=f.txt", nil)
	delReq.Header.Set(headerFileChecksum, sha256hex(body40))
	delRR := httptest.NewRecorder()
	mux.ServeHTTP(delRR, delReq)
	if delRR.Code != http.StatusOK {
		t.Fatalf("删除应 200, got %d: %s", delRR.Code, delRR.Body.String())
	}
	if got := env.h.quotaBucketFor("alice", "user").Usage(); got != 0 {
		t.Fatalf("删除后 user 桶 Usage()=%d want 0", got)
	}

	listReq := httptest.NewRequest("GET", "/api/versions?filename=f.txt", nil)
	listRR := httptest.NewRecorder()
	mux.ServeHTTP(listRR, listReq)
	if listRR.Code != http.StatusOK {
		t.Fatalf("列版本应 200, got %d", listRR.Code)
	}
	var listResp struct {
		Versions []struct {
			VersionID int64 `json:"version_id"`
		} `json:"versions"`
	}
	if err := json.Unmarshal(listRR.Body.Bytes(), &listResp); err != nil || len(listResp.Versions) == 0 {
		t.Fatalf("版本列表异常: %v body=%s", err, listRR.Body.String())
	}
	restoreReq := httptest.NewRequest("POST",
		"/api/versions/restore?filename=f.txt&version_id="+strconv.FormatInt(listResp.Versions[0].VersionID, 10), nil)
	restoreRR := httptest.NewRecorder()
	mux.ServeHTTP(restoreRR, restoreReq)
	if restoreRR.Code != http.StatusOK {
		t.Fatalf("恢复版本应 200, got %d body=%s", restoreRR.Code, restoreRR.Body.String())
	}
	if got := env.h.quotaBucketFor("alice", "user").Usage(); got != encUsage {
		t.Fatalf("恢复后 user 桶 Usage()=%d want %d（应与同内容上传的物理口径一致）", got, encUsage)
	}
}
