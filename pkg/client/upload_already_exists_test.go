// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/cocomhub/sproxy/pkg/netutil"
)

// TestUpload_409MapsToAlreadyExists 锁定「目标已存在（同名不同内容）」的哨兵：
// `sclient upload --skip-existing` 靠 `errors.Is(err, ErrAlreadyExists)` 判定跳过。
func TestUpload_409MapsToAlreadyExists(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"success":false,"message":"同名文件已存在但 checksum 不匹配"}`))
	}))
	t.Cleanup(srv.Close)
	c := NewFileClient(srv.URL, WithHTTPClient(&http.Client{Transport: netutil.IsolatedTransport()}))

	dir := t.TempDir()
	local := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(local, []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	_, err := c.Upload(context.Background(), local, "a.txt")
	if !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("409 已存在应映射 ErrAlreadyExists：%v", err)
	}

	// 其它 409（不含「已存在」）不得误判。
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"success":false,"message":"other conflict"}`))
	}))
	t.Cleanup(srv2.Close)
	c2 := NewFileClient(srv2.URL, WithHTTPClient(&http.Client{Transport: netutil.IsolatedTransport()}))
	if _, err := c2.Upload(context.Background(), local, "a.txt"); errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("非同名冲突不应映射：%v", err)
	}
}
