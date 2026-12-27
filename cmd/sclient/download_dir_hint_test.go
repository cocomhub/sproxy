// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/cocomhub/sproxy/pkg/cli"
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

// TestAnnotateDownloadError_DirectoryHintViaList 锁定 Stat 404 卷的兜底路径：
// secretdata 等卷对目录的 Stat 也返回 404（真机复验）⇒ 再用 List 探测到内容即为目录。
func TestAnnotateDownloadError_DirectoryHintViaList(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/files/stat":
			w.WriteHeader(http.StatusNotFound)
		case "/api/files":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"files":[{"name":"a.bin","size":2}]}`))
		default:
			http.Error(w, "unexpected: "+r.URL.Path, http.StatusInternalServerError)
		}
	}))
	t.Cleanup(ts.Close)
	svc := client.NewFileClient(ts.URL)

	err := annotateDownloadError(context.Background(), svc, "v/dir", fmt.Errorf("下载失败: %w", client.ErrNotFound))
	if err == nil || !strings.Contains(err.Error(), "是目录") {
		t.Fatalf("Stat 404 + List 有内容应判为目录：%v", err)
	}
	// List 也为空（不存在或空目录）⇒ 保持原始错误。
	ts2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/files" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"files":[]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(ts2.Close)
	svc2 := client.NewFileClient(ts2.URL)
	err2 := annotateDownloadError(context.Background(), svc2, "v/missing", fmt.Errorf("下载失败: %w", client.ErrNotFound))
	if err2 == nil || strings.Contains(err2.Error(), "是目录") {
		t.Fatalf("List 空时不应判为目录：%v", err2)
	}
}

// TestSkipSingleDownload_SidecarErrorHasRemotePrefix 锁定单文件跳过路径的侧车失败带
// `<remote>: ` 前缀（与正常下载路径一致，否则用户看不出是哪个文件）。
func TestSkipSingleDownload_SidecarErrorHasRemotePrefix(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/files/stat":
			w.Header().Set("X-File-Size", "4")
			w.Header().Set("X-File-Checksum", "x")
			w.WriteHeader(http.StatusOK)
		case "/api/files/meta":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			http.Error(w, "unexpected: "+r.URL.Path, http.StatusInternalServerError)
		}
	}))
	t.Cleanup(ts.Close)
	svc := client.NewFileClient(ts.URL)

	dir := t.TempDir()
	local := filepath.Join(dir, "a.bin")
	if err := os.WriteFile(local, []byte("abcd"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.Flags().Bool("skip-existing", true, "")
	cmd.Flags().Bool(flagWithMeta, true, "")
	done, err := skipSingleDownload(cmd, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, svc, "v/a.bin", local)
	if !done || err == nil {
		t.Fatalf("应跳过并报侧车错：done=%v err=%v", done, err)
	}
	if !strings.HasPrefix(err.Error(), "v/a.bin: meta 侧车:") {
		t.Fatalf("错误应带 <remote>: 前缀：%v", err)
	}
}
