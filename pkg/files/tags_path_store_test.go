// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// tags_path_store_test.go 钉住「标签改为**路径派生**存储」（2026-12 用户裁定）。
//
// 旧形态 `meta/tags/<sha256(rel)>.json` 把 rel 揉进哈希，导致三类反复缺陷：
// rename 需逐文件重算哈希（目录改名要遍历子树）、删除要两处同步（漏一处即永久孤儿，
// 实测修过 3 次）、与 meta（路径派生）无法共用迁移逻辑。
//
// 新形态 `meta/user/<rel>.tags` 与 `meta/user/<rel>.meta` 同目录同派生方式。

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestTagsStoreRel_PathDerived 路径形态：与 meta 同前缀、保留目录层级、不哈希。
func TestTagsStoreRel_PathDerived(t *testing.T) {
	t.Parallel()
	cases := []struct{ rel, want string }{
		{"a.txt", "meta/user/a.txt.tags"},
		{"sub/dir/b.bin", "meta/user/sub/dir/b.bin.tags"},
	}
	for _, tc := range cases {
		if got := tagsStoreRel(tc.rel); got != tc.want {
			t.Fatalf("tagsStoreRel(%q) = %q, want %q", tc.rel, got, tc.want)
		}
	}
	// 与 meta sidecar 同目录族（rename 可用同一套"整文件改名"逻辑）。
	if !strings.HasPrefix(tagsStoreRel("x"), "meta/user/") {
		t.Fatalf("标签应与 meta 同前缀 meta/user/，got %q", tagsStoreRel("x"))
	}
}

// TestTags_LegacyHashedFileMigrated 旧形态（哈希文件名）在首次读取时**惰性迁移**到新路径。
func TestTags_LegacyHashedFileMigrated(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()
	body := []byte("legacy-tag")
	env.upload(t, "alice", "sub/legacy.txt", body, sha256Hex(body), 0)
	tnt := env.tenantFor("alice")

	// 手工按**旧形态**落一个标签文件（模拟升级前打的标）。
	legacyRel := legacyTagsStoreRel("sub/legacy.txt")
	if err := tnt.Root().MkdirAll(filepath.ToSlash(filepath.Dir(legacyRel)), 0o755); err != nil {
		t.Fatalf("mkdir legacy: %v", err)
	}
	abs, aok := tnt.Root().Abs(legacyRel)
	if !aok {
		t.Fatal("Abs 失败")
	}
	if err := os.WriteFile(filepath.FromSlash(abs), []byte(`{"tags":["old-style"]}`), 0o644); err != nil {
		t.Fatalf("写 legacy 标签: %v", err)
	}
	// 前置：新路径此时不存在。
	if _, err := tnt.Root().Stat(tagsStoreRel("sub/legacy.txt")); err == nil {
		t.Fatal("前置：新路径不应存在")
	}

	// 读：应命中旧形态并返回标签。
	if got := loadTagsFromStore(tnt, "sub/legacy.txt"); len(got) != 1 || got[0] != "old-style" {
		t.Fatalf("旧形态标签应可读，got %v", got)
	}
	// 迁移：新路径已写入、旧文件已删。
	if _, err := tnt.Root().Stat(tagsStoreRel("sub/legacy.txt")); err != nil {
		t.Fatalf("迁移后新路径应存在: %v", err)
	}
	if _, err := tnt.Root().Stat(legacyRel); !os.IsNotExist(err) {
		t.Fatalf("迁移后旧文件应删除, stat err = %v", err)
	}
}

// TestTags_RenameKeepsSingleFile 路径派生后 rename 只搬一个文件（不再逐文件重算哈希）：
// 目录改名后子树标签仍可读（行为不变，实现变简单）。
func TestTags_RenameKeepsSingleFile(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()
	tnt := env.tenantFor("alice")
	body := []byte("dir-rename")
	env.upload(t, "alice", "d1/f.txt", body, sha256Hex(body), 0)
	if err := env.svc.TagFiles("alice", []string{"d1/f.txt"}, []string{"kept"}); err != nil {
		t.Fatalf("TagFiles: %v", err)
	}
	if _, err := env.svc.RenameFile(context.Background(), RenameFileInput{
		Owner: "alice", From: "d1", To: "d2",
	}); err != nil {
		t.Fatalf("目录改名: %v", err)
	}
	if got := loadTagsFromStore(tnt, "d2/f.txt"); len(got) != 1 || got[0] != "kept" {
		t.Fatalf("目录改名后标签应跟随, got %v", got)
	}
	// 旧路径的标签文件必须不残留（路径派生 ⇒ 整文件改名，天然只有一份）。
	if _, err := tnt.Root().Stat(tagsStoreRel("d1/f.txt")); !os.IsNotExist(err) {
		t.Fatalf("旧路径标签不应残留, stat err = %v", err)
	}
}
