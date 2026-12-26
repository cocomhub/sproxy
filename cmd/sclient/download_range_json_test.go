// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/cmd/sclient/internal/state"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
)

func newRangeMock(t *testing.T) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/download/chunk") {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("abc"))
			return
		}
		http.Error(w, "unexpected: "+r.URL.Path, http.StatusNotFound)
	}))
	t.Cleanup(ts.Close)
	return ts
}

// TestRangeDownload_JSONWithOutput 锁定 `--offset/--length --json`（带 output）的 stdout 契约：
// 必须是一个 JSON 文档（此前打印一行中文「已下载区间 …」破坏 JSON）。
func TestRangeDownload_JSONWithOutput(t *testing.T) {
	t.Parallel()
	ts := newRangeMock(t)
	dir := t.TempDir()
	out := filepath.Join(dir, "chunk.bin")

	svc := client.NewFileClient(ts.URL)
	var stdout, stderr strings.Builder
	cmd := NewCmdDownload(clientfactory.NewMock(svc, nil), cli.IOStreams{Out: &stdout, ErrOut: &stderr}, &state.State{})
	cmd.Flags().Bool("json", false, "")
	_ = cmd.Flags().Set("json", "true")
	cmd.SetArgs([]string{"--offset", "0", "--length", "3", "v/a.bin", out})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("range --json: %v（stderr=%s）", err, stderr.String())
	}
	var doc struct {
		Stats struct {
			Files []struct {
				Path   string `json:"path"`
				Remote string `json:"remote"`
				Bytes  int64  `json:"bytes"`
			} `json:"files"`
		} `json:"stats"`
	}
	if uerr := json.Unmarshal([]byte(stdout.String()), &doc); uerr != nil {
		t.Fatalf("stdout 应为一个 JSON 文档：%v（%q）", uerr, stdout.String())
	}
	if len(doc.Stats.Files) != 1 || doc.Stats.Files[0].Bytes != 3 || doc.Stats.Files[0].Remote != "v/a.bin" {
		t.Fatalf("stats 不符：%q", stdout.String())
	}
}

// TestRangeDownload_JSONWithoutOutputRejected 锁定「`--json` 与无 output 的区间下载互斥」：
// 无 output 时 stdout 写纯字节，与「stdout 只一个 JSON 文档」冲突 ⇒ 显式拒绝并指路。
func TestRangeDownload_JSONWithoutOutputRejected(t *testing.T) {
	t.Parallel()
	ts := newRangeMock(t)
	svc := client.NewFileClient(ts.URL)
	var stdout, stderr strings.Builder
	cmd := NewCmdDownload(clientfactory.NewMock(svc, nil), cli.IOStreams{Out: &stdout, ErrOut: &stderr}, &state.State{})
	cmd.Flags().Bool("json", false, "")
	_ = cmd.Flags().Set("json", "true")
	cmd.SetArgs([]string{"--offset", "0", "--length", "3", "v/a.bin"})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "--json") {
		t.Fatalf("应拒绝 --json + 无 output 区间下载：%v", err)
	}
	if stdout.Len() != 0 {
		t.Fatalf("拒绝时 stdout 不应有内容：%q", stdout.String())
	}
}
