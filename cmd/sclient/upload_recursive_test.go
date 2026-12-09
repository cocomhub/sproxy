// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestExpandUploadArgs_FilePassthrough 单个文件原样透传（remote 为空 ⇒ 由既有路径解析处理）。
func TestExpandUploadArgs_FilePassthrough(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "a.txt")
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	items, err := expandUploadArgs([]string{p}, false)
	if err != nil {
		t.Fatalf("expand: %v", err)
	}
	if len(items) != 1 || items[0].local != p || items[0].remote != "" {
		t.Fatalf("文件应原样透传：%+v", items)
	}
}

// TestExpandUploadArgs_DirRequiresRecursive 目录未加 --recursive ⇒ **明确报错**（此前是
// "is a directory" 的底层错误，用户无从下手）。
func TestExpandUploadArgs_DirRequiresRecursive(t *testing.T) {
	t.Parallel()
	d := t.TempDir()
	if _, err := expandUploadArgs([]string{d}, false); err == nil {
		t.Fatal("目录未加 --recursive 必须报错")
	} else if !strings.Contains(err.Error(), "--recursive") {
		t.Fatalf("错误必须提示 --recursive，实得: %v", err)
	}
}

// TestExpandUploadArgs_RecursiveKeepsStructure 递归收集并**保留目录内相对结构**。
func TestExpandUploadArgs_RecursiveKeepsStructure(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "series")
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"a.txt", "sub/b.txt"} {
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(rel)), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	items, err := expandUploadArgs([]string{root}, true)
	if err != nil {
		t.Fatalf("expand: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("应收集 2 个文件，实得 %d：%+v", len(items), items)
	}
	got := map[string]bool{}
	for _, it := range items {
		got[it.remote] = true
	}
	for _, want := range []string{"series/a.txt", "series/sub/b.txt"} {
		if !got[want] {
			t.Fatalf("远端相对路径应保留结构，缺少 %q（实得 %v）", want, got)
		}
	}
}

// TestExpandUploadArgs_MissingPath 不存在的路径 ⇒ 明确报错（不静默跳过）。
func TestExpandUploadArgs_MissingPath(t *testing.T) {
	t.Parallel()
	if _, err := expandUploadArgs([]string{filepath.Join(t.TempDir(), "nope")}, false); err == nil {
		t.Fatal("不存在的路径应报错")
	}
}
