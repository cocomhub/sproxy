// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// issues_test.go 钉住 `sclient issues` 的查询参数与输出（2026-12-06）：
// 事项此前只能经 API/Web UI 查看，真机验证时 CLI 无法自查。

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/pkg/cli"
)

func TestIssuesCmd_QueryAndOutput(t *testing.T) {
	t.Parallel()
	var gotStatus, gotKind, gotVol string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/issues" {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		gotStatus, gotKind, gotVol = q.Get("status"), q.Get("kind"), q.Get("volume")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"total": 2, "stats": map[string]int{"needs_human": 1, "pending": 1},
			"items": []map[string]any{
				{"kind": "blob_chunk_missing", "volume": "v1", "path": "a/x.bin", "status": "needs_human",
					"detail": "缺 1 块", "retryable": false, "attempts": 0, "occurrences": 3},
				{"kind": "blob_pending_verify", "volume": "", "path": "a/y.bin", "status": "pending",
					"detail": "", "retryable": true, "attempts": 1, "occurrences": 1},
			},
		})
	}))
	t.Cleanup(ts.Close)

	var buf strings.Builder
	cmd := NewCmdIssues(clientfactory.NewMock(newTestClient(t, ts.URL), nil),
		cli.IOStreams{Out: &buf, ErrOut: io.Discard})
	cmd.SetArgs([]string{"--status", "needs_human", "--kind", "blob_chunk_missing", "--volume", "v1"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("issues: %v", err)
	}
	if gotStatus != "needs_human" || gotKind != "blob_chunk_missing" || gotVol != "v1" {
		t.Fatalf("过滤参数未透传：status=%q kind=%q vol=%q", gotStatus, gotKind, gotVol)
	}
	out := buf.String()
	for _, want := range []string{"事项总数: 2", "needs_human=1", "blob_chunk_missing", "缺 1 块", "人工", "自动重试"} {
		if !strings.Contains(out, want) {
			t.Fatalf("输出缺少 %q：\n%s", want, out)
		}
	}
}

// TestIssuesCmd_JSON --json 输出原始响应（便于脚本消费）。
func TestIssuesCmd_JSON(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"total": 0, "stats": map[string]int{}, "items": []any{}})
	}))
	t.Cleanup(ts.Close)
	var buf strings.Builder
	cmd := NewCmdIssues(clientfactory.NewMock(newTestClient(t, ts.URL), nil),
		cli.IOStreams{Out: &buf, ErrOut: io.Discard})
	cmd.SetArgs([]string{"--json"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("issues --json: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(buf.String()), &m); err != nil {
		t.Fatalf("输出不是合法 JSON: %v\n%s", err, buf.String())
	}
	if m["total"] != float64(0) {
		t.Fatalf("total 应为 0：%v", m["total"])
	}
}
