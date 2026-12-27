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
