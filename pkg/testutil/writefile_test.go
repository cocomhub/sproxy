// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package testutil

import (
	"os"
	"path/filepath"
	"testing"
)

// TestWriteFile 钉住两条隐含约定：`/` 分隔自动转平台分隔符、父目录自动创建。
func TestWriteFile(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	WriteFile(t, root, "a/b/c.txt", "hello")

	got, err := os.ReadFile(filepath.Join(root, "a", "b", "c.txt"))
	if err != nil {
		t.Fatalf("读回失败（父目录未创建或分隔符未转换）: %v", err)
	}
	if string(got) != "hello" {
		t.Fatalf("内容 = %q", got)
	}
	if _, serr := os.Stat(filepath.Join(root, "a", "b", "c.txt")); serr != nil {
		t.Fatalf("Stat: %v", serr)
	}
	if got := ReadFile(t, root, "a/b/c.txt"); got != "hello" {
		t.Fatalf("ReadFile = %q（写读两端必须同源转换）", got)
	}
}
