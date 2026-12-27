// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/cocomhub/sproxy/pkg/netutil"
)

// TestDownload_404MapsToErrNotFound 锁定下载 404 的哨兵映射（供 CLI 补「远端是目录」等提示）：
// 单流路径（singleStreamDownload）此前用 fmt.Errorf 裸错误 ⇒ `errors.Is(err, ErrNotFound)` 为 false。
func TestDownload_404MapsToErrNotFound(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"success":false,"message":"文件不存在"}`))
	}))
	t.Cleanup(srv.Close)
	c := NewFileClient(srv.URL, WithHTTPClient(&http.Client{Transport: netutil.IsolatedTransport()}))

	dst := filepath.Join(t.TempDir(), "out.bin")
	err := c.DownloadResumableNoAutoChunk(context.Background(), "v/dir", dst)
	if err == nil {
		t.Fatal("应报错")
	}
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("404 下载应映射 ErrNotFound：%v", err)
	}
	// 其它状态码不误映射。
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv2.Close)
	c2 := NewFileClient(srv2.URL, WithHTTPClient(&http.Client{Transport: netutil.IsolatedTransport()}))
	if err := c2.DownloadResumableNoAutoChunk(context.Background(), "v/x", dst); errors.Is(err, ErrNotFound) {
		t.Fatalf("500 不应映射 ErrNotFound：%v", err)
	}
}

// TestGetFileStat_404MapsToErrNotFound 锁定分块下载前置 Stat 的 404 映射：
// 此前返回裸 `无法获取文件信息: x (HTTP 404)` ⇒ `download --chunked` 指向远端目录时
// 也走不到「是目录，用 -r」的诊断（errors.Is(ErrNotFound) 为 false）。
func TestGetFileStat_404MapsToErrNotFound(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	c := NewFileClient(srv.URL, WithHTTPClient(&http.Client{Transport: netutil.IsolatedTransport()}))
	_, _, _, err := getFileStat(context.Background(), c, "v/dir", "")
	if err == nil || !errors.Is(err, ErrNotFound) {
		t.Fatalf("stat 404 应映射 ErrNotFound：%v", err)
	}
	// 非 404 不误映射。
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv2.Close)
	c2 := NewFileClient(srv2.URL, WithHTTPClient(&http.Client{Transport: netutil.IsolatedTransport()}))
	if _, _, _, err := getFileStat(context.Background(), c2, "v/x", ""); errors.Is(err, ErrNotFound) {
		t.Fatalf("500 不应映射 ErrNotFound：%v", err)
	}
}
