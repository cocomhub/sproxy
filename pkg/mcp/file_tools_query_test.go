// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package mcp

// file_tools_query_test.go 补 `fileTools` 的 **6 个工具实现**（此前 0 覆盖）：
// `list_files` / `search` / `stat` / `mkdir` / `share_create` / `cloud_download`。
//
// 为什么必须钉：这些是 **MCP 客户端（AI）唯一的文件面**。它们此前只有 read/write/delete
// 有覆盖，其余 6 个「能用但没人测」—— 而参数校验、空参数、未装配 FileClient、上游错误
// 都是**静默出错**的位置（返回给模型的是错误文本，不是崩溃，所以不会被任何门禁发现）。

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

// queryMock 覆盖 6 个工具用到的端点（127.0.0.1 loopback）。
//
// 语义与真实服务端一致的最小集：
//   - GET  /api/files?subdir=      → {"files":[...]}
//   - GET  /api/files/search?q=    → {"files":[...]}
//   - HEAD /api/files/stat         → 响应头 X-File-*
//   - POST /mkdir                  → 201 {"success":true}
//   - POST /api/shares             → ShareLink
//   - POST /api/cloud/download     → CloudTask
func queryMock(t *testing.T) (*httptest.Server, *queryCalls) {
	t.Helper()
	calls := &queryCalls{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/files":
			sub := r.URL.Query().Get("subdir")
			calls.mu.Lock()
			calls.subdir = sub
			calls.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"files":[{"name":"a.txt","size":5,"checksum":"c1","is_dir":false,"volume":"v1"}]}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/files/search":
			q := r.URL.Query().Get("q")
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"files":[{"name":%q,"size":7,"is_dir":false}]}`, "hit-"+q)
		case r.Method == http.MethodHead && r.URL.Path == "/api/files/stat":
			w.Header().Set("X-File-Size", "9")
			w.Header().Set("X-File-Checksum", "deadbeef")
			w.Header().Set("X-File-MTime", "0")
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/mkdir":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"success":true}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/shares":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"token":"tok-1","filename":"a.txt","expires_at":"2026-01-01T00:00:00Z"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/cloud/download":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"task-1","url":"https://example.com/a.bin","status":"queued"}`))
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	t.Cleanup(ts.Close)
	return ts, calls
}

// queryCalls 记录 mock 实际收到的查询参数（用于断言「参数真的被透传」——
// 只有断言可见结果不够：`FileInfo` 会丢弃未知字段，名字里带参也只是间接证据）。
type queryCalls struct {
	mu     sync.Mutex
	subdir string
}

// newQueryTools 构造连到 mock 的 fileTools，并返回 mock 的调用记录。
func newQueryTools(t *testing.T) (*fileTools, *queryCalls) {
	t.Helper()
	ts, calls := queryMock(t)
	fc := client.NewFileClient(ts.URL, client.WithAccessKey("ak-test", "sk-test"), client.WithAccessKeyID("sk-1"))
	return &fileTools{fc: fc, volume: "v1"}, calls
}

// lastSubdir 返回 mock 最近一次收到的 subdir。
func (c *queryCalls) lastSubdir() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.subdir
}

// TestFileTools_ListFiles 锁定 list_files：参数透传 subdir + 结果原样 JSON 序列化。
func TestFileTools_ListFiles(t *testing.T) {
	t.Parallel()
	tools, calls := newQueryTools(t)
	out, err := tools.listFiles(t.Context(), json.RawMessage(`{"subdir":"docs"}`))
	if err != nil {
		t.Fatalf("listFiles: %v", err)
	}
	if !strings.Contains(out, `"name":"a.txt"`) {
		t.Fatalf("结果未返回: %s", out)
	}
	// 断言**实际收到的查询参数**（服务端把 subdir 规整为 "/docs"）。
	if got := calls.lastSubdir(); strings.TrimPrefix(got, "/") != "docs" {
		t.Fatalf("subdir 未透传，服务端收到 %q", got)
	}
}

// TestFileTools_Search 锁定 search：query 必填 + 结果透传。
func TestFileTools_Search(t *testing.T) {
	t.Parallel()
	tools, _ := newQueryTools(t)

	out, err := tools.search(t.Context(), json.RawMessage(`{"query":"abc"}`))
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if !strings.Contains(out, "hit-abc") {
		t.Fatalf("query 未透传: %s", out)
	}

	// 空 query 必须报错（不是全量搜索）。
	if _, eerr := tools.search(t.Context(), json.RawMessage(`{}`)); eerr == nil {
		t.Fatal("空 query 必须被拒绝")
	}
}

// TestFileTools_StatAndMkdir 锁定 stat 必填 filename、mkdir 必填 dirname，且成功路径不报错。
func TestFileTools_StatAndMkdir(t *testing.T) {
	t.Parallel()
	tools, _ := newQueryTools(t)

	out, err := tools.stat(t.Context(), json.RawMessage(`{"filename":"a.txt"}`))
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if !strings.Contains(out, "deadbeef") {
		t.Fatalf("stat 结果应含 checksum: %s", out)
	}
	if _, eerr := tools.stat(t.Context(), json.RawMessage(`{}`)); eerr == nil {
		t.Fatal("空 filename 必须被拒绝")
	}

	if _, merr := tools.mkdir(t.Context(), json.RawMessage(`{"dirname":"newdir"}`)); merr != nil {
		t.Fatalf("mkdir: %v", merr)
	}
	if _, merr := tools.mkdir(t.Context(), json.RawMessage(`{}`)); merr == nil {
		t.Fatal("空 dirname 必须被拒绝")
	}
}

// TestFileTools_ShareCreate 锁定 share_create：filename 必填 + 返回 ShareLink。
func TestFileTools_ShareCreate(t *testing.T) {
	t.Parallel()
	tools, _ := newQueryTools(t)

	out, err := tools.shareCreate(t.Context(), json.RawMessage(`{"filename":"a.txt"}`))
	if err != nil {
		t.Fatalf("shareCreate: %v", err)
	}
	if !strings.Contains(out, "tok-1") {
		t.Fatalf("分享结果应含 token: %s", out)
	}
	if _, eerr := tools.shareCreate(t.Context(), json.RawMessage(`{}`)); eerr == nil {
		t.Fatal("空 filename 必须被拒绝")
	}
}

// TestFileTools_CloudDownload 锁定 cloud_download：url 必填 + 返回 CloudTask。
func TestFileTools_CloudDownload(t *testing.T) {
	t.Parallel()
	tools, _ := newQueryTools(t)

	out, err := tools.cloudDownload(t.Context(), json.RawMessage(`{"url":"https://example.com/a.bin"}`))
	if err != nil {
		t.Fatalf("cloudDownload: %v", err)
	}
	if !strings.Contains(out, "task-1") {
		t.Fatalf("任务结果应含 id: %s", out)
	}
	if _, eerr := tools.cloudDownload(t.Context(), json.RawMessage(`{}`)); eerr == nil {
		t.Fatal("空 url 必须被拒绝")
	}
}

// TestFileTools_UnwiredClient 锁定「未装配 FileClient」必须明确报错（不得 panic / 静默成功）。
func TestFileTools_UnwiredClient(t *testing.T) {
	t.Parallel()
	bare := &fileTools{}
	cases := map[string]func() (string, error){
		"listFiles":   func() (string, error) { return bare.listFiles(t.Context(), json.RawMessage(`{}`)) },
		"search":      func() (string, error) { return bare.search(t.Context(), json.RawMessage(`{"query":"q"}`)) },
		"stat":        func() (string, error) { return bare.stat(t.Context(), json.RawMessage(`{"filename":"a"}`)) },
		"mkdir":       func() (string, error) { return bare.mkdir(t.Context(), json.RawMessage(`{"dirname":"d"}`)) },
		"shareCreate": func() (string, error) { return bare.shareCreate(t.Context(), json.RawMessage(`{"filename":"a"}`)) },
		"cloudDownload": func() (string, error) {
			return bare.cloudDownload(t.Context(), json.RawMessage(`{"url":"https://example.com/x"}`))
		},
	}
	for name, call := range cases {
		if _, err := call(); err == nil {
			t.Fatalf("%s 未装配 FileClient 时必须报错", name)
		}
	}
}

// TestFileTools_InvalidArgs 锁定参数非法（非 JSON 对象）时返回 ErrInvalidToolArgs 语义。
func TestFileTools_InvalidArgs(t *testing.T) {
	t.Parallel()
	tools, _ := newQueryTools(t)
	if _, err := tools.listFiles(t.Context(), json.RawMessage(`"not-an-object"`)); err == nil {
		t.Fatal("非法 arguments 必须被拒绝")
	}
}
