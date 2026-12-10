// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cocomhub/sproxy/pkg/netutil"
)

// TestSearchFull_PreservesIncompleteFlags 锁定：搜索的 truncated/partial/failed_volumes
// 必须**原样透出**（此前只返回 []FileInfo ⇒ CLI/脚本无法区分「只有这些」与「被截断」）。
func TestSearchFull_PreservesIncompleteFlags(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"files":[{"name":"a.txt","size":1}],"total":1,"truncated":true,"partial":true,"failed_volumes":["slow-vol"]}`))
	}))
	t.Cleanup(srv.Close)
	c := NewFileClient(srv.URL, WithHTTPClient(&http.Client{Transport: netutil.IsolatedTransport()}))
	res, err := c.SearchFull(context.Background(), "a", "", 0)
	if err != nil {
		t.Fatalf("SearchFull: %v", err)
	}
	if !res.Truncated {
		t.Fatal("truncated 必须保留")
	}
	if !res.Partial || len(res.FailedVolumes) != 1 || res.FailedVolumes[0] != "slow-vol" {
		t.Fatalf("partial/failed_volumes 必须保留：%+v", res)
	}
	if len(res.Files) != 1 || res.Files[0].Name != "a.txt" {
		t.Fatalf("files 解析错误：%+v", res.Files)
	}
}
