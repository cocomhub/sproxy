// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGetDedupReport_ParsesResponseAndQuery(t *testing.T) {
	t.Parallel()
	var gotQuery map[string]string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/dedup/report", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		gotQuery = map[string]string{
			"mode": q.Get("mode"), "subdir": q.Get("subdir"), "owner": q.Get("owner"),
			"volume": q.Get("volume"), "max_files": q.Get("max_files"),
		}
		_, _ = w.Write([]byte(`{"mode":"scan","owner":"alice","scanned_files":3,"total_bytes":30,"duplicate_bytes":10,` +
			`"truncated":true,"groups":[{"checksum":"deadbeef","size":10,"refs":[` +
			`{"volume":"v1","rel":"user/a.txt","mod_time":123},{"volume":"v1","rel":"user/b.txt","mod_time":456}]}],` +
			`"errors":[{"rel":"user/bad","reason":"denied"}]}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	got, err := NewFileClient(srv.URL).GetDedupReport(context.Background(), DedupReportOptions{
		Mode: "scan", Subdir: "docs", Owner: "alice", Volume: "v1", MaxFiles: 10,
	})
	if err != nil {
		t.Fatalf("GetDedupReport: %v", err)
	}
	wantQ := map[string]string{"mode": "scan", "subdir": "docs", "owner": "alice", "volume": "v1", "max_files": "10"}
	for k, want := range wantQ {
		if gotQuery[k] != want {
			t.Fatalf("query %s=%q want %q", k, gotQuery[k], want)
		}
	}
	if got.Mode != "scan" || got.Owner != "alice" || got.ScannedFiles != 3 || got.TotalBytes != 30 || got.DuplicateBytes != 10 || !got.Truncated {
		t.Fatalf("report 字段错: %+v", got)
	}
	if len(got.Groups) != 1 || got.Groups[0].Checksum != "deadbeef" || len(got.Groups[0].Refs) != 2 || got.Groups[0].Refs[1].Rel != "user/b.txt" {
		t.Fatalf("groups 解析错: %+v", got.Groups)
	}
	if len(got.Errors) != 1 || got.Errors[0].Rel != "user/bad" {
		t.Fatalf("errors 解析错: %+v", got.Errors)
	}
	if _, err := json.Marshal(got); err != nil {
		t.Fatalf("DedupReport 不可 JSON 编码: %v", err)
	}
}

func TestGetDedupReport_ServerErrorReported(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/dedup/report", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"mode 必须是 ledger 或 scan"}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	if _, err := NewFileClient(srv.URL).GetDedupReport(context.Background(), DedupReportOptions{Mode: "bogus"}); err == nil {
		t.Fatal("4xx 必须返回错误")
	}
}
