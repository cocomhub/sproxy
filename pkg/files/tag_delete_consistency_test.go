// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// tag_delete_consistency_test.go 钉住「用户标签随删除的收敛语义」
// （2026-12 用户要求「增删查改后依旧准确无误」+「所有内容一起管理」）。
//
// 语义口径：
//   - **硬删** ⇒ 标签必须清理（否则 `meta/tags/<sha256(rel)>.json` 永久残留：
//     存储泄漏 + 用户删了文件但标签/打标行为仍在）；
//   - **软删**（回收站）⇒ 标签**保留**（rel 不变，恢复后标签仍在 —— 与 meta sidecar
//     的 `metaShouldClean` 取舍一致）。

import (
	"context"
	"testing"
)

// TestTags_ClearedOnHardDelete 硬删后标签文件应消失。
func TestTags_ClearedOnHardDelete(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()

	body := []byte("tagged-then-deleted")
	env.upload(t, "alice", "a.txt", body, sha256Hex(body), 0)
	if err := env.svc.TagFiles("alice", []string{"a.txt"}, []string{"red"}); err != nil {
		t.Fatalf("TagFiles: %v", err)
	}
	tnt := env.tenantFor("alice")
	if got := loadTagsFromStore(tnt, "a.txt"); len(got) != 1 {
		t.Fatalf("前置：a.txt 应有标签, got %v", got)
	}

	if _, err := env.svc.DeleteFile(context.Background(), DeleteFileInput{
		Owner: "alice", RemotePath: "a.txt", ExpectedChecksum: sha256Hex(body),
	}); err != nil {
		t.Fatalf("硬删: %v", err)
	}

	if got := loadTagsFromStore(tnt, "a.txt"); len(got) != 0 {
		t.Fatalf("硬删后标签应清理, got %v（标签文件成孤儿：存储泄漏 + 打标行为残留）", got)
	}
}

// TestTags_RetainedOnSoftDelete 软删（回收站）后标签应保留，供恢复。
func TestTags_RetainedOnSoftDelete(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()

	body := []byte("tagged-then-soft-deleted")
	env.upload(t, "alice", "b.txt", body, sha256Hex(body), 0)
	if err := env.svc.TagFiles("alice", []string{"b.txt"}, []string{"blue"}); err != nil {
		t.Fatalf("TagFiles: %v", err)
	}
	tnt := env.tenantFor("alice")

	if _, err := env.svc.DeleteFile(context.Background(), DeleteFileInput{
		Owner: "alice", RemotePath: "b.txt", ExpectedChecksum: sha256Hex(body), SoftDelete: true,
	}); err != nil {
		t.Fatalf("软删: %v", err)
	}

	if got := loadTagsFromStore(tnt, "b.txt"); len(got) != 1 || got[0] != "blue" {
		t.Fatalf("软删后标签应保留（可恢复）, got %v", got)
	}
}
