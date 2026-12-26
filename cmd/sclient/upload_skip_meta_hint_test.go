// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/state"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
)

// TestUploadOneFile_SkipExistingMetaNotAppliedHint 锁定「跳过但给了 meta/tags」时的提示：
// 跳过时**没有发出写请求** ⇒ 本次 meta/tags 未落远端（此前静默丢弃，用户以为已更新）。
func TestUploadOneFile_SkipExistingMetaNotAppliedHint(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"success":false,"message":"目标卷 \"v\" 已存在同名文件"}`))
	}))
	t.Cleanup(ts.Close)
	svc := client.NewFileClient(ts.URL)

	dir := t.TempDir()
	src := filepath.Join(dir, "a.bin")
	if err := os.WriteFile(src, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	ios := cli.IOStreams{Out: &buf, ErrOut: &buf}
	opts := uploadOptions{skipExisting: true, metaExtra: map[string]any{"code": "TEST-1"}}
	if err := uploadOneFile(context.Background(), svc, uploadItem{local: src}, ios,
		&state.State{}, opts, NewTransferStats(), ""); err != nil {
		t.Fatalf("跳过不应返回错误：%v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "跳过（目标已存在）") {
		t.Fatalf("应有跳过行：%s", out)
	}
	// 命中跳过时**不应**先打印「上传失败」噪声（否则用户看到失败行，误以为出错）。
	if strings.Contains(out, "上传失败") {
		t.Fatalf("跳过时不应打印上传失败行：%s", out)
	}
	if !strings.Contains(out, "未应用到远端") {
		t.Fatalf("给了 meta 时跳过应提示未落远端：%s", out)
	}
	// 没有任何 meta 时不应加噪声。
	buf.Reset()
	if err := uploadOneFile(context.Background(), svc, uploadItem{local: src}, ios,
		&state.State{}, uploadOptions{skipExisting: true}, NewTransferStats(), ""); err != nil {
		t.Fatalf("跳过不应返回错误：%v", err)
	}
	if strings.Contains(buf.String(), "未应用到远端") {
		t.Fatalf("无 meta 时不应提示：%s", buf.String())
	}
}
