// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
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

func dedupTestServer(t *testing.T, seenQuery *map[string]string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/dedup/report", func(w http.ResponseWriter, r *http.Request) {
		if seenQuery != nil {
			*seenQuery = map[string]string{
				"mode": r.URL.Query().Get("mode"), "volume": r.URL.Query().Get("volume"),
				"max_files": r.URL.Query().Get("max_files"),
			}
		}
		_, _ = w.Write([]byte(`{"mode":"scan","owner":"alice","scanned_files":2,"total_bytes":2048,"duplicate_bytes":1024,` +
			`"groups":[{"checksum":"deadbeefcafebabe","size":1024,"refs":[` +
			`{"volume":"v1","rel":"user/a.txt"},{"volume":"v1","rel":"user/b.txt"}]}],` +
			`"errors":[{"rel":"user/bad","reason":"denied"}]}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestDedupCmd_ShowsHumanReport(t *testing.T) {
	t.Parallel()
	var seen map[string]string
	srv := dedupTestServer(t, &seen)
	var buf bytes.Buffer
	cmd := newCmdDedup(clientfactory.NewMock(client.NewFileClient(srv.URL), nil),
		cli.IOStreams{Out: &buf, ErrOut: io.Discard})
	cmd.SetContext(context.Background())
	if err := cmd.Flags().Set("mode", "scan"); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Flags().Set("volume", "v1"); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Flags().Set("max-files", "20"); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Execute(); err != nil {
		t.Fatalf("dedup: %v", err)
	}
	if seen["mode"] != "scan" || seen["volume"] != "v1" || seen["max_files"] != "20" {
		t.Fatalf("query 传递错: %+v", seen)
	}
	out := buf.String()
	for _, want := range []string{"模式：scan", "alice", "重复组", "user/a.txt", "user/b.txt", "扫描错误", "user/bad"} {
		if !strings.Contains(out, want) {
			t.Fatalf("输出缺少 %q:\n%s", want, out)
		}
	}
}

func TestDedupCmd_JSONOutput(t *testing.T) {
	t.Parallel()
	srv := dedupTestServer(t, nil)
	var buf bytes.Buffer
	cmd := newCmdDedup(clientfactory.NewMock(client.NewFileClient(srv.URL), nil),
		cli.IOStreams{Out: &buf, ErrOut: io.Discard})
	cmd.Flags().Bool("json", false, "JSON 输出")
	if err := cmd.Flags().Set("json", "true"); err != nil {
		t.Fatal(err)
	}
	cmd.SetContext(context.Background())
	if err := cmd.Execute(); err != nil {
		t.Fatalf("dedup --json: %v", err)
	}
	var got client.DedupReport
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("输出不是合法 JSON: %v\n%s", err, buf.String())
	}
	if got.Mode != "scan" || len(got.Groups) != 1 || got.DuplicateBytes != 1024 {
		t.Fatalf("JSON 内容错: %+v", got)
	}
}
