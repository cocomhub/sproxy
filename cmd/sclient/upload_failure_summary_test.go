// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/state"
	"github.com/cocomhub/sproxy/pkg/cli"
)

// TestUploadFailureSummary 锁定并发上传的失败汇总**必须带原因**（与 download 的
// `remote: err` 对称）：只列路径时用户无法判断该重试、改名还是查配额。
func TestUploadFailureSummary(t *testing.T) {
	t.Parallel()
	if err := uploadFailureSummary(nil, 3); err != nil {
		t.Fatalf("无失败应返回 nil：%v", err)
	}
	err := uploadFailureSummary([]string{"a.bin: HTTP 409 已存在", "b.bin: 配额不足"}, 3)
	if err == nil {
		t.Fatal("应返回错误")
	}
	msg := err.Error()
	for _, want := range []string{"2/3", "a.bin: HTTP 409 已存在", "b.bin: 配额不足", "; "} {
		if !strings.Contains(msg, want) {
			t.Fatalf("汇总缺 %q：%s", want, msg)
		}
	}
}

// TestUploadOneFile_MetaErrorsCarryPath 锁定 meta 相关失败**带文件路径**（与上传/下载错误同一前缀层）。
//
// 用 `--meta-sidecar` + 非法侧车 JSON：错误在**使用 svc 之前**返回，因此可传 nil client。
func TestUploadOneFile_MetaErrorsCarryPath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	src := filepath.Join(dir, "a.bin")
	if werr := os.WriteFile(src, []byte("x"), 0o644); werr != nil {
		t.Fatal(werr)
	}
	if werr := os.WriteFile(src+".spxmeta.json", []byte("{not json"), 0o644); werr != nil {
		t.Fatal(werr)
	}
	ios := cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}
	err := uploadOneFile(context.Background(), nil, uploadItem{local: src}, ios, &state.State{},
		uploadOptions{metaSidecar: true}, NewTransferStats(), "")
	if err == nil {
		t.Fatal("非法侧车应报错")
	}
	if !strings.HasPrefix(err.Error(), src+": ") {
		t.Fatalf("meta 错误应带文件路径前缀：%v", err)
	}
}
