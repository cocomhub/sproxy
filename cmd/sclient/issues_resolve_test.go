// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// issues_resolve_test.go 钉住 `sclient issues-resolve` 的契约（2026-12-06）：
// note 必填（审计依据）；id 与 note 必须原样透传；服务端未确认时不能谎报成功。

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

func TestIssuesResolveCmd_PassesIDAndNote(t *testing.T) {
	t.Parallel()
	var gotID, gotNote string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/issues/resolve" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		gotID = r.URL.Query().Get("id")
		gotNote = r.URL.Query().Get("note")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "id": gotID})
	}))
	t.Cleanup(ts.Close)

	var buf strings.Builder
	cmd := NewCmdIssuesResolve(clientfactory.NewMock(newTestClient(t, ts.URL), nil),
		cli.IOStreams{Out: &buf, ErrOut: io.Discard})
	cmd.SetArgs([]string{"abc123", "--note", "已用 repair-chunks --from-parity 修复"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("issues-resolve: %v", err)
	}
	if gotID != "abc123" {
		t.Fatalf("id 未透传：%q", gotID)
	}
	if !strings.Contains(gotNote, "repair-chunks") {
		t.Fatalf("note 未透传：%q", gotNote)
	}
	if !strings.Contains(buf.String(), "已标记为已处置") {
		t.Fatalf("输出应确认成功：%q", buf.String())
	}
}

// TestIssuesResolveCmd_RequiresNote note 为空 ⇒ 本地即拒绝（不发请求）。
func TestIssuesResolveCmd_RequiresNote(t *testing.T) {
	t.Parallel()
	called := false
	ts := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	t.Cleanup(ts.Close)
	cmd := NewCmdIssuesResolve(clientfactory.NewMock(newTestClient(t, ts.URL), nil),
		cli.IOStreams{Out: io.Discard, ErrOut: io.Discard})
	cmd.SetArgs([]string{"abc123"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("缺 --note 必须报错")
	}
	if called {
		t.Fatal("缺 --note 时不应发请求（服务端也会拒绝，但不该白跑一趟）")
	}
}
