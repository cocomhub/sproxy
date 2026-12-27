// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/client"
)

// TestAnnotateDownloadError_DirectoryHint 锁定「单文件下载指向远端目录」的诊断：
// 404 + Stat 显示是目录 ⇒ 明确说「是目录」并指路 `download -r`（不再是「文件不存在」）。
func TestAnnotateDownloadError_DirectoryHint(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/files/stat" {
			w.Header().Set("X-File-IsDir", "true")
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Error(w, "unexpected: "+r.URL.Path, http.StatusInternalServerError)
	}))
	t.Cleanup(ts.Close)
	svc := client.NewFileClient(ts.URL)

	err := annotateDownloadError(context.Background(), svc, "v/dir", fmt.Errorf("下载失败: %w", client.ErrNotFound))
	if err == nil || !strings.Contains(err.Error(), "是目录") || !strings.Contains(err.Error(), "download -r") {
		t.Fatalf("是目录应明确指路 -r：%v", err)
	}
	if strings.Contains(err.Error(), "文件不存在") {
		t.Fatalf("不应保留误导的 404 文案：%v", err)
	}

	// 非 404 错误：保持 `<remote>: <err>` 前缀。
	plain := annotateDownloadError(context.Background(), svc, "v/a.bin", errors.New("boom"))
	if plain == nil || !strings.HasPrefix(plain.Error(), "v/a.bin: ") {
		t.Fatalf("应加路径前缀：%v", plain)
	}
}
