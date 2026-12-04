// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// tag_trash_purge_consistency_test.go 钉住「回收站永久删除时清标签」
// （2026-12 一致性核对：`docs/derived-data.md` 原记的已知边界）。
//
// 语义链：软删 ⇒ 标签**保留**（可恢复）；清空/单条永久删除 ⇒ 标签**清理**。
// 标签键是 `sha256(原 rel)`，而 trash 条目名是 `flattenRel(原 rel).__deleted__<nano>`
// ⇒ 必须经 `unflattenRel` 还原原 rel 才能算对哈希。

import (
	"context"
	"os"
	"path"
	"testing"
)

// softDeleteAndTagged 上传并软删一个文件，返回其 trash 条目相对路径。
func softDeleteAndTagged(t *testing.T, env *dirsEnv, rel, tag string) string {
	t.Helper()
	body := []byte("trash-tagged-" + rel)
	env.upload(t, "alice", rel, body, sha256Hex(body), 0)
	if err := env.svc.TagFiles("alice", []string{rel}, []string{tag}); err != nil {
		t.Fatalf("TagFiles: %v", err)
	}
	if _, err := env.svc.DeleteFile(context.Background(), DeleteFileInput{
		Owner: "alice", RemotePath: rel, ExpectedChecksum: sha256Hex(body), SoftDelete: true,
	}); err != nil {
		t.Fatalf("软删: %v", err)
	}
	tnt := env.tenantFor("alice")
	trashAbs, ok := tnt.Root().Abs("trash")
	if !ok {
		t.Fatalf("取 trash 绝对路径失败")
	}
	flat := flattenRel("user/" + rel)
	entries, err := os.ReadDir(pathDirJoin(trashAbs, path.Dir(flat)))
	if err != nil || len(entries) == 0 {
		t.Fatalf("trash 应有条目: err=%v n=%d", err, len(entries))
	}
	return trashPrefix + path.Dir(flat) + "/" + entries[0].Name()
}

func pathDirJoin(base, rel string) string {
	return base + string(os.PathSeparator) + replaceSlash(rel)
}

func replaceSlash(s string) string {
	out := []rune(s)
	for i, r := range out {
		if r == '/' {
			out[i] = os.PathSeparator
		}
	}
	return string(out)
}

// TestTags_RetainedWhileInTrash 软删后（未清空）标签仍保留，供恢复。
func TestTags_RetainedWhileInTrash(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()
	softDeleteAndTagged(t, env, "keep.txt", "keep")

	if got := loadTagsFromStore(env.tenantFor("alice"), "keep.txt"); len(got) != 1 || got[0] != "keep" {
		t.Fatalf("软删后标签应保留, got %v", got)
	}
}

// TestTags_ClearedOnPurgeTrashEntry 单条永久删除后标签应清理。
func TestTags_ClearedOnPurgeTrashEntry(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()
	trashRel := softDeleteAndTagged(t, env, "purge.txt", "gone")
	tnt := env.tenantFor("alice")

	if err := env.svc.PurgeTrashEntry(context.Background(), "alice", "", trashRel); err != nil {
		t.Fatalf("PurgeTrashEntry: %v", err)
	}
	if got := loadTagsFromStore(tnt, "purge.txt"); len(got) != 0 {
		t.Fatalf("永久删除后标签应清理, got %v（`meta/tags/<sha256(原rel)>.json` 成永久孤儿）", got)
	}
}

// TestTags_ClearedOnEmptyTrash 清空回收站后标签应清理。
func TestTags_ClearedOnEmptyTrash(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()
	softDeleteAndTagged(t, env, "empty.txt", "gone2")
	softDeleteAndTagged(t, env, "sub/empty2.txt", "gone3")
	tnt := env.tenantFor("alice")

	if _, err := env.svc.EmptyTrash(context.Background(), "alice"); err != nil {
		t.Fatalf("EmptyTrash: %v", err)
	}
	for _, rel := range []string{"empty.txt", "sub/empty2.txt"} {
		if got := loadTagsFromStore(tnt, rel); len(got) != 0 {
			t.Fatalf("清空回收站后 %s 的标签应清理, got %v", rel, got)
		}
	}
}
