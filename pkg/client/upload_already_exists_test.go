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
	"strings"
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

// TestUpload_AlreadyExistsErrorPrefix 锁定**用户可见文案**：错误必须以原服务端文案开头
// （哨兵放最后），否则 CLI 会打出 `already exists: 上传失败 (HTTP 409)…`。
func TestUpload_AlreadyExistsErrorPrefix(t *testing.T) {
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
	if err == nil {
		t.Fatal("应报错")
	}
	if !strings.HasPrefix(err.Error(), "上传失败") {
		t.Fatalf("错误文案应以原错误开头：%q", err.Error())
	}
	if !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("仍需可判定哨兵：%v", err)
	}
}
