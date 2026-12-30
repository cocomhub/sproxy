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

// TestQuota_VersionDeleteEncryptedReleasesPhysical 加密卷上删除版本必须按物理占用释放配额
// （与 SaveVersion 提交口径一致）：旧实现把版本明文逻辑长度当释放值，卷无足迹能力时回落
// 逻辑长度 ⇒ 每次删版本少释放密文开销 (C-P)，version 桶配额永久幽灵占用。
func TestQuota_VersionDeleteEncryptedReleasesPhysical(t *testing.T) {
	t.Parallel()
	env := newOwnerEnv(t)
	env.setOwnerQuota("alice", 1<<20)
	if err := env.h.tenantFor("alice").Root().SetEncryption(bytes.Repeat([]byte{9}, 32)); err != nil {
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
	mux.HandleFunc("DELETE /api/versions", wrap(env.h.versionSvc.HandleDelete))

	body60 := []byte(strings.Repeat("a", 60))
	if code, resp := uploadAs(t, mux, "f.txt", body60); code != http.StatusOK {
		t.Fatalf("首次上传应 200, got %d: %s", code, resp)
	}
	// 覆盖写触发 SaveVersion（版本桶记入 body60 的加密物理大小）。
	body40 := []byte(strings.Repeat("b", 40))
	if code, resp := uploadAs(t, mux, "f.txt", body40); code != http.StatusOK {
		t.Fatalf("覆盖上传应 200, got %d: %s", code, resp)
	}
	delReq := httptest.NewRequest("POST", "/delete?filename=f.txt", nil)
	delReq.Header.Set(headerFileChecksum, sha256hex(body40))
	delRR := httptest.NewRecorder()
	mux.ServeHTTP(delRR, delReq)
	if delRR.Code != http.StatusOK {
		t.Fatalf("删除当前文件应 200, got %d: %s", delRR.Code, delRR.Body.String())
	}
	if got := env.h.quotaBucketFor("alice", "version").Usage(); got <= int64(len(body60)) {
		t.Fatalf("前置：加密卷版本桶提交应为物理口径 > %d，got %d", len(body60), got)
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
	vid := listResp.Versions[0].VersionID
	delVerReq := httptest.NewRequest(http.MethodDelete,
		"/api/versions?filename=f.txt&version_id="+strconv.FormatInt(vid, 10), nil)
	delVerRR := httptest.NewRecorder()
	mux.ServeHTTP(delVerRR, delVerReq)
	if delVerRR.Code != http.StatusOK {
		t.Fatalf("删除版本应 200, got %d: %s", delVerRR.Code, delVerRR.Body.String())
	}
	if got := env.h.quotaBucketFor("alice", "version").Usage(); got != 0 {
		t.Fatalf("删除版本后 version 桶 Usage()=%d want 0（应按物理口径释放，不得残留言明文与密文差额）", got)
	}
}
