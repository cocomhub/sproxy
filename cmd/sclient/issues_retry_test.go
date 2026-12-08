// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// issues_retry_test.go 钉住「重排」与「标记已解决」的语义差异 + 批量安全边界（2026-12-07）。

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
	"github.com/spf13/cobra"
)

// TestCollectRetryTargets_DefaultScopesNeedsHumanAndResolved 默认同时收 needs_human 与 resolved。
func TestCollectRetryTargets_DefaultScopesNeedsHumanAndResolved(t *testing.T) {
	t.Parallel()
	var seen []string
	f := &fakeIssueLister{onList: func(q client.IssueListQuery) []client.IssueItem {
		seen = append(seen, q.Status)
		if q.Status == "needs_human" {
			return []client.IssueItem{{ID: "a"}}
		}
		return []client.IssueItem{{ID: "b"}}
	}}
	ids, err := collectRetryTargets(newBareCmd(t), f, retryOpts{kind: "blob_chunk_missing"})
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if len(ids) != 2 || ids[0] != "a" || ids[1] != "b" {
		t.Fatalf("应同时收两种状态：%v（查询状态 %v）", ids, seen)
	}
}

// TestCollectRetryTargets_Limit 限制条数时提前返回。
func TestCollectRetryTargets_Limit(t *testing.T) {
	t.Parallel()
	f := &fakeIssueLister{onList: func(client.IssueListQuery) []client.IssueItem {
		return []client.IssueItem{{ID: "a"}, {ID: "b"}, {ID: "c"}}
	}}
	ids, err := collectRetryTargets(newBareCmd(t), f, retryOpts{kind: "k", limit: 2})
	if err != nil || len(ids) != 2 {
		t.Fatalf("应截断到 2 条：%v %v", ids, err)
	}
}

// TestRunIssuesRetry_BatchRequiresKind 批量必须限定 kind（防误重排整张清单）。
func TestRunIssuesRetry_BatchRequiresKind(t *testing.T) {
	t.Parallel()
	var out, errOut bytes.Buffer
	ios := cli.IOStreams{Out: &out, ErrOut: &errOut}
	err := runIssuesRetry(newBareCmd(t), ios, nil, nil, retryOpts{all: true})
	if err == nil || !strings.Contains(err.Error(), "--kind") {
		t.Fatalf("批量必须要求 --kind：%v", err)
	}
}

// TestReopenIssue_CallsReopenEndpoint 与 resolve 走**不同**端点（语义不同，不能复用）。
func TestReopenIssue_CallsReopenEndpoint(t *testing.T) {
	t.Parallel()
	var gotPath string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	c := client.NewFileClient(srv.URL, client.WithHTTPClient(srv.Client()))
	if err := c.ReopenIssue(context.Background(), "x1", false); err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if gotPath != "/api/issues/reopen" {
		t.Fatalf("必须走 /api/issues/reopen（实际 %s）", gotPath)
	}
}

// fakeIssueLister 是批量拉取的替身。
type fakeIssueLister struct {
	onList func(client.IssueListQuery) []client.IssueItem
}

func (f *fakeIssueLister) ListIssues(_ context.Context, q client.IssueListQuery) (*client.IssueListResponse, error) {
	return &client.IssueListResponse{Items: f.onList(q)}, nil
}

// newBareCmd 返回带 context 的最小 cobra 命令（避免依赖具体子命令）。
func newBareCmd(t *testing.T) *cobra.Command {
	t.Helper()
	c := &cobra.Command{}
	c.SetContext(context.Background())
	return c
}
