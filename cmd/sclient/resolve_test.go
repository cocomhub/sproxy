// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// resolve_test.go 钉住 `sclient resolve` 的两种输出与「唯一命中」判据（2026-12-06）。

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
)

func newResolveMock(t *testing.T) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/resolve" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"kind": "pikpak_share",
			"files": []map[string]any{
				{"name": "a.mp4", "size": 100, "direct_link": "https://cdn/a"},
				{"name": "b.mp4", "size": 200, "direct_link": "https://cdn/b"},
				{"name": "b.mp4", "size": 300, "direct_link": "https://cdn/b2"},
			},
		})
	}))
	t.Cleanup(ts.Close)
	return ts
}

func TestResolveCmd_ListAndDirectOnly(t *testing.T) {
	t.Parallel()
	ts := newResolveMock(t)
	var buf strings.Builder
	cmd := NewCmdResolve(clientfactory.NewMock(newTestClient(t, ts.URL), nil),
		cli.IOStreams{Out: &buf, ErrOut: io.Discard})
	cmd.SetArgs([]string{"https://share.example/p/X"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "pikpak_share") || !strings.Contains(out, "a.mp4") || !strings.Contains(out, "https://cdn/b2") {
		t.Fatalf("应列出类型与文件清单：%s", out)
	}

	// --direct-only + --pick-name（含大小二次确认）⇒ 只输出直链。
	var buf2 strings.Builder
	cmd2 := NewCmdResolve(clientfactory.NewMock(newTestClient(t, ts.URL), nil),
		cli.IOStreams{Out: &buf2, ErrOut: io.Discard})
	cmd2.SetArgs([]string{"https://share.example/p/X", "--pick-name", "b.mp4", "--pick-size", "200", "--direct-only"})
	if err := cmd2.Execute(); err != nil {
		t.Fatalf("resolve --pick: %v", err)
	}
	if got := strings.TrimSpace(buf2.String()); got != "https://cdn/b" {
		t.Fatalf("应只输出唯一命中直链，实际 %q", got)
	}
}

func TestPickDirect_RejectsAmbiguous(t *testing.T) {
	t.Parallel()
	info := &client.ResolveInfo{Files: []client.ResolvedFile{
		{Name: "c.mp4", Size: 100, DirectLink: "https://cdn/c1"},
		{Name: "c.mp4", Size: 100, DirectLink: "https://cdn/c2"},
	}}
	if _, err := pickDirect(info, "c.mp4", 100); err == nil || !strings.Contains(err.Error(), "无法唯一确定") {
		t.Fatalf("多命中必须报错：%v", err)
	}
	if _, err := pickDirect(info, "nope", 0); err == nil {
		t.Fatal("0 命中必须报错")
	}
}
