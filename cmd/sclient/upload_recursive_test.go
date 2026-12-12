// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/state"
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

// TestExpandUploadArgs_EmptyDirFails 锁定「空目录上传不得静默成功」
// （2026-12-11，与 `download -r` 的「远端目录为空」报错对称）。
func TestExpandUploadArgs_EmptyDirFails(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// 只有 meta 侧车（会被排除）也视为空。
	if err := os.WriteFile(filepath.Join(dir, "a.txt.spxmeta.json"), []byte(`{"extra":{"code":"X"}}`), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	_, err := expandUploadArgs([]string{dir}, true)
	if err == nil || !strings.Contains(err.Error(), "没有可上传的文件") {
		t.Fatalf("空目录应报错：%v", err)
	}
	// 有文件 ⇒ 正常。
	if werr := os.WriteFile(filepath.Join(dir, "b.txt"), []byte("b"), 0o644); werr != nil {
		t.Fatalf("write: %v", werr)
	}
	items, err := expandUploadArgs([]string{dir}, true)
	if err != nil || len(items) != 1 {
		t.Fatalf("非空目录应通过：%v %+v", err, items)
	}
}

// TestExpandUploadArgs_ReversedTargetURI 锁定**顺序写反**的可诊断错误（2026-12-11）：
// `upload -r vaultlocal:/x ./src` 会把远端 URI 当本地路径 stat ⇒ 此前只说「无法访问」，
// 用户误以为远端不存在。现在指路「目标 URI 必须放最后一个参数」。
func TestExpandUploadArgs_ReversedTargetURI(t *testing.T) {
	t.Parallel()
	_, err := expandUploadArgs([]string{"vaultlocal:/some/dir", t.TempDir()}, true)
	if err == nil || !strings.Contains(err.Error(), "最后一个参数") {
		t.Fatalf("应指路目标 URI 位置：%v", err)
	}
	// 普通不存在的本地路径仍报「无法访问」（不误判）。
	if _, err := expandUploadArgs([]string{filepath.Join(t.TempDir(), "nope.txt")}, false); err == nil ||
		!strings.Contains(err.Error(), "无法访问") {
		t.Fatalf("普通缺失应报无法访问：%v", err)
	}
}

// TestDetectRemotePathCollisions 锁定**远端路径冲突预检**（2026-12-11 数据完整性）：
// `upload a/x.txt b/x.txt <目标目录>` ⇒ 带目录/绝对本地路径只保留末段 ⇒ 两者远端同为
// `<目标>/x.txt` ⇒ 后者静默覆盖前者（用户以为传了两个）。现在上传前报错。
func TestDetectRemotePathCollisions(t *testing.T) {
	t.Parallel()
	st := &state.State{}
	// 冲突：两个不同目录的同名文件 → 目标目录下同名。
	items := []uploadItem{
		{local: filepath.Join("/tmp", "a", "x.txt")},
		{local: filepath.Join("/tmp", "b", "x.txt")},
	}
	err := detectRemotePathCollisions(items, st, "dest")
	if err == nil || !strings.Contains(err.Error(), "同一远端路径") {
		t.Fatalf("应检出冲突：%v", err)
	}
	if !strings.Contains(err.Error(), "x.txt") {
		t.Fatalf("错误应列出路径：%v", err)
	}
	// 不冲突：不同文件名 / 递归给出的不同相对路径。
	ok := []uploadItem{
		{local: filepath.Join("/tmp", "a", "x.txt")},
		{local: filepath.Join("/tmp", "b", "y.txt")},
	}
	if err := detectRemotePathCollisions(ok, st, "dest"); err != nil {
		t.Fatalf("不同文件名不应冲突：%v", err)
	}
	// 同一本地文件重复（幂等重传）不应报冲突。
	same := []uploadItem{
		{local: filepath.Join("/tmp", "a", "x.txt")},
		{local: filepath.Join("/tmp", "a", "x.txt")},
	}
	if err := detectRemotePathCollisions(same, st, "dest"); err != nil {
		t.Fatalf("同一文件重复不应冲突：%v", err)
	}
	rec := []uploadItem{
		{local: filepath.Join("/tmp", "src", "s1", "a.txt"), remote: "src/s1/a.txt"},
		{local: filepath.Join("/tmp", "src", "s2", "a.txt"), remote: "src/s2/a.txt"},
	}
	if err := detectRemotePathCollisions(rec, st, "dest"); err != nil {
		t.Fatalf("递归相对路径不同不应冲突：%v", err)
	}
}
