// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package testutil

import (
	"path/filepath"
	"slices"
	"testing"
)

// TestWriteFiles 钉住「map → 文件树」：子目录自动创建、内容逐字写入。
func TestWriteFiles(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	WriteFiles(t, root, map[string]string{"a.txt": "hello", "dir/b.bin": "0123456789"})

	if got := FindFilesContaining(t, root, "hello"); len(got) != 1 ||
		filepath.Base(got[0]) != "a.txt" {
		t.Fatalf("hello 应只在 a.txt 中，got %v", got)
	}
	if got := FindFilesContaining(t, root, "0123456789"); len(got) != 1 ||
		filepath.Base(got[0]) != "b.bin" {
		t.Fatalf("二进制串应只在 b.bin 中，got %v", got)
	}
}

// TestFindFilesContaining 钉住两条约定：目录不计入、无命中返回空。
func TestFindFilesContaining(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	WriteFile(t, root, "x/marker.txt", "needle-here")
	WriteFile(t, root, "y/other.txt", "nothing")

	got := FindFilesContaining(t, root, "needle-here")
	if len(got) != 1 || filepath.Base(got[0]) != "marker.txt" {
		t.Fatalf("应只命中 marker.txt，got %v", got)
	}
	if !slices.ContainsFunc(got, func(p string) bool { return filepath.Base(p) == "marker.txt" }) {
		t.Fatalf("命中路径异常: %v", got)
	}
	if hits := FindFilesContaining(t, root, "absent-token"); len(hits) != 0 {
		t.Fatalf("无命中必须返回空，got %v", hits)
	}
	// 目录名含 needle 不算命中（只查文件内容）。
	if hits := FindFilesContaining(t, root, "x"); len(hits) != 0 {
		t.Fatalf("目录名不应计入，got %v", hits)
	}
}
