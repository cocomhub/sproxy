// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/cocomhub/sproxy/pkg/client"
)

type extraCalls struct {
	mu          sync.Mutex
	revoked     string
	dedupQuery  string
	syncTaskID  string
	shareMethod string
}

func newExtraTools(t *testing.T) (*fileTools, *extraCalls) {
	t.Helper()
	calls := &extraCalls{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/shares":
			calls.mu.Lock()
			calls.shareMethod = "list"
			calls.mu.Unlock()
			_, _ = w.Write([]byte(`{"shares":[{"token":"tok-1","filename":"a.txt","created_at":"2026-01-01T00:00:00Z","expires_at":"2026-01-02T00:00:00Z"}]}`))
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/shares/"):
			calls.mu.Lock()
			calls.revoked = strings.TrimPrefix(r.URL.Path, "/api/shares/")
			calls.mu.Unlock()
			_, _ = w.Write([]byte(`{"success":true}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/sync/tasks":
			_, _ = w.Write([]byte(`{"success":true,"tasks":[{"id":"sync-1","status":"completed"}]}`))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/sync/tasks/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/sync/tasks/")
			calls.mu.Lock()
			calls.syncTaskID = id
			calls.mu.Unlock()
			_, _ = fmt.Fprintf(w, `{"id":%q,"status":"completed"}`, id)
		case r.Method == http.MethodGet && r.URL.Path == "/api/dedup/report":
			calls.mu.Lock()
			calls.dedupQuery = r.URL.RawQuery
			calls.mu.Unlock()
			_, _ = w.Write([]byte(`{"mode":"scan","owner":"alice","scanned_files":1,"total_bytes":5,"duplicate_bytes":0,"groups":[]}`))
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	t.Cleanup(ts.Close)
	fc := client.NewFileClient(ts.URL, client.WithAccessKey("ak-test", "sk-test"), client.WithAccessKeyID("sk-1"))
	return &fileTools{fc: fc, volume: "vctx"}, calls
}

func TestFileTools_ShareListAndRevoke(t *testing.T) {
	t.Parallel()
	tools, calls := newExtraTools(t)
	out, err := tools.shareList(t.Context(), json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("shareList: %v", err)
	}
	if !strings.Contains(out, "tok-1") {
		t.Fatalf("shareList 输出缺 token: %s", out)
	}
	if _, err := tools.shareRevoke(t.Context(), json.RawMessage(`{"token":"tok-1"}`)); err != nil {
		t.Fatalf("shareRevoke: %v", err)
	}
	if _, err := tools.shareRevoke(t.Context(), json.RawMessage(`{}`)); err == nil {
		t.Fatal("空 token 必须拒绝")
	}
	calls.mu.Lock()
	defer calls.mu.Unlock()
	if calls.revoked != "tok-1" {
		t.Fatalf("撤销 token=%q want tok-1", calls.revoked)
	}
}

func TestFileTools_SyncStatusListAndDetail(t *testing.T) {
	t.Parallel()
	tools, calls := newExtraTools(t)
	list, err := tools.syncStatus(t.Context(), json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("syncStatus list: %v", err)
	}
	if !strings.Contains(list, "sync-1") {
		t.Fatalf("列表缺任务: %s", list)
	}
	detail, err := tools.syncStatus(t.Context(), json.RawMessage(`{"id":"sync-9"}`))
	if err != nil {
		t.Fatalf("syncStatus detail: %v", err)
	}
	if !strings.Contains(detail, `"id":"sync-9"`) {
		t.Fatalf("详情错误: %s", detail)
	}
	calls.mu.Lock()
	defer calls.mu.Unlock()
	if calls.syncTaskID != "sync-9" {
		t.Fatalf("请求任务 id=%q want sync-9", calls.syncTaskID)
	}
}

func TestFileTools_DedupReport(t *testing.T) {
	t.Parallel()
	tools, calls := newExtraTools(t)
	out, err := tools.dedupReport(t.Context(), json.RawMessage(`{"mode":"scan","subdir":"docs","owner":"alice","max_files":5}`))
	if err != nil {
		t.Fatalf("dedupReport: %v", err)
	}
	if !strings.Contains(out, `"mode":"scan"`) || !strings.Contains(out, `"owner":"alice"`) {
		t.Fatalf("dedup 输出错误: %s", out)
	}
	calls.mu.Lock()
	defer calls.mu.Unlock()
	for _, want := range []string{"mode=scan", "subdir=docs", "owner=alice", "volume=vctx", "max_files=5"} {
		if !strings.Contains(calls.dedupQuery, want) {
			t.Fatalf("query=%q 缺少 %q", calls.dedupQuery, want)
		}
	}
	if _, err := tools.dedupReport(t.Context(), json.RawMessage(`{"max_files":-1}`)); err == nil {
		t.Fatal("负数 max_files 必须拒绝")
	}
}

func TestFileTools_ExtraUnwired(t *testing.T) {
	t.Parallel()
	bare := &fileTools{}
	if _, err := bare.shareList(t.Context(), json.RawMessage(`{}`)); err == nil {
		t.Fatal("未装配 FileClient 必须报错")
	}
	if _, err := bare.shareRevoke(t.Context(), json.RawMessage(`{"token":"t"}`)); err == nil {
		t.Fatal("未装配 FileClient 必须报错")
	}
	if _, err := bare.syncStatus(t.Context(), json.RawMessage(`{}`)); err == nil {
		t.Fatal("未装配 FileClient 必须报错")
	}
	if _, err := bare.dedupReport(t.Context(), json.RawMessage(`{}`)); err == nil {
		t.Fatal("未装配 FileClient 必须报错")
	}
}
