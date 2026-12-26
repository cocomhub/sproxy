// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/storage"
)

type stubContentLocator struct {
	paths []string
	ok    bool
}

func (s stubContentLocator) LocateByChecksum(context.Context, string, string, string) ([]string, bool) {
	return s.paths, s.ok
}

// TestLocateByChecksumHTTP_NilPathsAsEmptyArray 无命中必须回 `paths:[]`（非 null）。
func TestLocateByChecksumHTTP_NilPathsAsEmptyArray(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.contentLocator = stubContentLocator{paths: nil, ok: true}
	env.rebuild()
	rr := env.serve(env.svc.LocateByChecksumHTTP, "alice", http.MethodGet,
		"/api/files/locate?volume=default&checksum="+strings.Repeat("a", 64))
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), `"paths":[]`) {
		t.Fatalf("无命中 paths 应为 [] 而非 null: %s", rr.Body.String())
	}
	var resp struct {
		Success bool     `json:"success"`
		Paths   []string `json:"paths"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil || !resp.Success || resp.Paths == nil {
		t.Fatalf("响应解析失败或 paths 为 nil: %v %s", err, rr.Body.String())
	}
	// supported=false（未装配/未知卷）仍必须 501，不得伪装无命中。
	env.contentLocator = stubContentLocator{ok: false}
	env.rebuild()
	rr = env.serve(env.svc.LocateByChecksumHTTP, "alice", http.MethodGet,
		"/api/files/locate?volume=default&checksum="+strings.Repeat("a", 64))
	if rr.Code != http.StatusNotImplemented {
		t.Fatalf("不支持应 501, got %d: %s", rr.Code, rr.Body.String())
	}
}

// TestBatchDelete_ExplicitUnknownVolumeFails 显式错卷不得被 AllowMissing 吞成 success/absent。
func TestBatchDelete_ExplicitUnknownVolumeFails(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableVolumes(t, "default", "other")
	env.enableWriteDefaults()
	writeUserFile(t, env, "alice", "user/keep.txt", "keep")

	req := postJSONReq(t, "alice", "/api/batch/delete", BatchDeleteRequest{Files: []BatchDeleteFile{
		{Filename: "keep.txt", Checksum: sha256Hex([]byte("keep")), Volume: "ghost"},
	}})
	rr := httptest.NewRecorder()
	env.svc.BatchDelete(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("batch delete status=%d body=%s", rr.Code, rr.Body.String())
	}
	var resp BatchResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("parse: %v body=%s", err, rr.Body.String())
	}
	if len(resp.Results) != 1 {
		t.Fatalf("results len=%d want 1", len(resp.Results))
	}
	if resp.Results[0].Success || !strings.Contains(resp.Results[0].Message, "卷不存在") {
		t.Fatalf("未知卷应失败: %+v", resp.Results[0])
	}
	// 默认卷文件不受影响（错卷条目不能删到默认卷）。
	if rr := env.serve(env.svc.ListFiles, "alice", http.MethodGet, "/api/files?subdir="); !strings.Contains(rr.Body.String(), "keep.txt") {
		t.Fatalf("默认卷文件应仍在: %s", rr.Body.String())
	}
}

// TestSearch_WriteWhileIndexUnloadedInvalidatesPersistedSnapshot 锁定「索引未载入时写入」
// 不得让随后的首次搜索命中旧持久化快照（必须重建看到新文件）。
func TestSearch_WriteWhileIndexUnloadedInvalidatesPersistedSnapshot(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	writeUserFile(t, env, "alice", "user/old.txt", "old")
	rr := env.serve(env.svc.SearchFiles, "alice", http.MethodGet, "/api/files/search?q=old")
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "old.txt") {
		t.Fatalf("初建索引应看到 old.txt: %d %s", rr.Code, rr.Body.String())
	}
	// 新 Service（索引未载入，但磁盘上存在刚才落盘的快照）。
	env.rebuild()
	writeUserFile(t, env, "alice", "user/new.txt", "new")
	env.svc.ApplyRootMutation(storage.Mutation{
		Op: storage.MutationWrite, Rel: "alice/user/new.txt", Root: env.defaultRoot(),
	})
	rr = env.serve(env.svc.SearchFiles, "alice", http.MethodGet, "/api/files/search?q=new")
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "new.txt") {
		t.Fatalf("写入后首次搜索应看到 new.txt（不得载入过期快照）: %d %s", rr.Code, rr.Body.String())
	}
}
