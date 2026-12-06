// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// issues_resolve_many_test.go 钉住批量闭环的安全默认（2026-12-06）：
// 必须 `--kind` 限定范围；默认 dry-run 不写；只有显式 `--dry-run=false` 才逐条提交。

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/pkg/cli"
)

func newIssuesMock(t *testing.T, resolved *atomic.Int32) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/issues":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total": 2, "stats": map[string]int{"needs_human": 2},
				"items": []map[string]any{
					{"id": "i1", "kind": "blob_chunk_missing", "path": "a/x", "status": "needs_human", "last_error": "未启用 erasure"},
					{"id": "i2", "kind": "blob_chunk_missing", "path": "a/y", "status": "needs_human"},
				},
			})
		case "/api/issues/resolve":
			resolved.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "id": r.URL.Query().Get("id")})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(func() {
		ts.Close()
		if n := resolved.Load(); n > 0 {
			t.Logf("resolved calls = %d", n)
		}
	})
	return ts
}

func TestIssuesResolveCmd_AllRequiresKind(t *testing.T) {
	t.Parallel()
	var resolved atomic.Int32
	ts := newIssuesMock(t, &resolved)
	cmd := NewCmdIssuesResolve(clientfactory.NewMock(newTestClient(t, ts.URL), nil),
		cli.IOStreams{Out: io.Discard, ErrOut: io.Discard})
	cmd.SetArgs([]string{"--all", "--note", "已修复", "--dry-run=false"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("--all 缺 --kind 必须报错（防误清整张清单）")
	}
	if resolved.Load() != 0 {
		t.Fatal("缺 --kind 时不应发任何 resolve 请求")
	}
}

func TestIssuesResolveCmd_AllDryRunByDefault(t *testing.T) {
	t.Parallel()
	var resolved atomic.Int32
	ts := newIssuesMock(t, &resolved)
	var buf strings.Builder
	cmd := NewCmdIssuesResolve(clientfactory.NewMock(newTestClient(t, ts.URL), nil),
		cli.IOStreams{Out: &buf, ErrOut: io.Discard})
	cmd.SetArgs([]string{"--all", "--kind", "blob_chunk_missing", "--note", "已修复"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("dry-run 应成功：%v", err)
	}
	if resolved.Load() != 0 {
		t.Fatalf("默认 dry-run 不得写（实际 %d 次）", resolved.Load())
	}
	if !strings.Contains(buf.String(), "dry-run") || !strings.Contains(buf.String(), "未启用 erasure") {
		t.Fatalf("dry-run 应列出将处理项与其 last_error：%s", buf.String())
	}
}

func TestIssuesResolveCmd_AllApply(t *testing.T) {
	t.Parallel()
	var resolved atomic.Int32
	ts := newIssuesMock(t, &resolved)
	var buf strings.Builder
	cmd := NewCmdIssuesResolve(clientfactory.NewMock(newTestClient(t, ts.URL), nil),
		cli.IOStreams{Out: &buf, ErrOut: io.Discard})
	cmd.SetArgs([]string{"--all", "--kind", "blob_chunk_missing", "--note", "已修复", "--dry-run=false"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("批量闭环失败：%v", err)
	}
	if got := resolved.Load(); got != 2 {
		t.Fatalf("应提交 2 条，实际 %d", got)
	}
	if !strings.Contains(buf.String(), "已标记 2 条") {
		t.Fatalf("输出应汇总：%s", buf.String())
	}
}
