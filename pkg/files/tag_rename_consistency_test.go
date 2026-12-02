// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// tag_rename_consistency_test.go 钉住「用户标签随文件/目录改名迁移」
// （2026-12 用户要求「增删查改后依旧准确无误」）。
//
// 标签存储路径是 `meta/tags/<sha256(rel)>.json` —— **rel 参与哈希**，因此改名后
// 新路径算出的哈希必然不同：若不迁移，标签对新名不可见、旧文件成孤儿。

import (
	"context"
	"testing"
)

// TestTags_FollowRename 文件改名后标签应跟着走。
func TestTags_FollowRename(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()

	body := []byte("tagged")
	env.upload(t, "alice", "a.txt", body, sha256Hex(body), 0)
	if err := env.svc.TagFiles("alice", []string{"a.txt"}, []string{"red"}); err != nil {
		t.Fatalf("TagFiles: %v", err)
	}
	if got := loadTagsFromStore(env.tenantFor("alice"), "a.txt"); len(got) != 1 || got[0] != "red" {
		t.Fatalf("前置：a.txt 应有标签 red, got %v", got)
	}

	if _, err := env.svc.RenameFile(context.Background(), RenameFileInput{
		Owner: "alice", From: "a.txt", To: "b.txt", ExpectedChecksum: sha256Hex(body),
	}); err != nil {
		t.Fatalf("RenameFile: %v", err)
	}

	if got := loadTagsFromStore(env.tenantFor("alice"), "b.txt"); len(got) != 1 || got[0] != "red" {
		t.Fatalf("改名后新路径应继承标签 red, got %v（标签未随改名迁移）", got)
	}
	// 旧路径不应残留标签文件（避免永久孤儿占用 meta 桶）。
	if got := loadTagsFromStore(env.tenantFor("alice"), "a.txt"); len(got) != 0 {
		t.Fatalf("旧路径不应残留标签, got %v", got)
	}
}

// TestTags_FollowDirRename 目录改名后，子树内文件的标签也应迁移。
func TestTags_FollowDirRename(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()

	body := []byte("tagged-in-dir")
	env.upload(t, "alice", "dir/f.txt", body, sha256Hex(body), 0)
	if err := env.svc.TagFiles("alice", []string{"dir/f.txt"}, []string{"blue"}); err != nil {
		t.Fatalf("TagFiles: %v", err)
	}

	if _, err := env.svc.RenameFile(context.Background(), RenameFileInput{
		Owner: "alice", From: "dir", To: "dir2",
	}); err != nil {
		t.Fatalf("目录改名: %v", err)
	}

	if got := loadTagsFromStore(env.tenantFor("alice"), "dir2/f.txt"); len(got) != 1 || got[0] != "blue" {
		t.Fatalf("目录改名后子树标签应随迁移, got %v", got)
	}
	if got := loadTagsFromStore(env.tenantFor("alice"), "dir/f.txt"); len(got) != 0 {
		t.Fatalf("旧目录路径不应残留标签, got %v", got)
	}
}
