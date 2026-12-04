// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// tag_copy_move_consistency_test.go 钉住「用户标签在复制 / 移动三种语义下的正确性」
// （2026-12 产品决策：**复制继承标签** + 用户要求「所有内容一起管理」）。
//
// 三种语义（必须同时成立，否则互相打架）：
//  1. copy 到新 rel   ⇒ 目标**继承**标签（产品决策）；
//  2. 跨卷 move 同 rel ⇒ 标签**保持**（标签是 owner 级、不按卷，rel 未变无需搬）；
//  3. move 到新 rel   ⇒ 标签**迁移**（源标签清、目标有）。
//
// 关键风险：`MoveFile` 复用 `CopyFile` 且删源走 `DeleteFile`（后者会 `removeTags`）
// ⇒ 若只做「copy 继承」，跨卷 move 同 rel 会在删源时把标签删掉（静默丢标签）。

import (
	"context"
	"testing"
)

// TestTags_InheritedOnCopy 复制到新路径应继承源标签，且源标签保持。
func TestTags_InheritedOnCopy(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()

	body := []byte("copy-source-with-tag")
	env.upload(t, "alice", "src.txt", body, sha256Hex(body), 0)
	if err := env.svc.TagFiles("alice", []string{"src.txt"}, []string{"red", "hot"}); err != nil {
		t.Fatalf("TagFiles: %v", err)
	}
	tnt := env.tenantFor("alice")

	if _, err := env.svc.CopyFile(context.Background(), CopyFileInput{
		Owner: "alice", From: "src.txt", To: "dst.txt",
	}); err != nil {
		t.Fatalf("CopyFile: %v", err)
	}

	got := loadTagsFromStore(tnt, "dst.txt")
	if len(got) != 2 || got[0] != "hot" || got[1] != "red" {
		t.Fatalf("复制目标应继承标签 [hot red], got %v", got)
	}
	if src := loadTagsFromStore(tnt, "src.txt"); len(src) != 2 {
		t.Fatalf("源标签应保持, got %v", src)
	}
}

// TestTags_RetainedAfterCrossVolumeMoveSameRel 跨卷移动（rel 不变）后标签应保持。
func TestTags_RetainedAfterCrossVolumeMoveSameRel(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()
	env.enableVolumes(t, "default", "vol2")

	body := []byte("cross-volume-same-rel")
	env.upload(t, "alice", "same.bin", body, sha256Hex(body), 0)
	if err := env.svc.TagFiles("alice", []string{"same.bin"}, []string{"keep"}); err != nil {
		t.Fatalf("TagFiles: %v", err)
	}
	tnt := env.tenantFor("alice")

	if _, err := env.svc.MoveFile(context.Background(), MoveFileInput{
		Owner: "alice", From: "same.bin", To: "same.bin", FromVol: "default", ToVol: "vol2",
	}); err != nil {
		t.Fatalf("跨卷 MoveFile: %v", err)
	}

	if got := loadTagsFromStore(tnt, "same.bin"); len(got) != 1 || got[0] != "keep" {
		t.Fatalf("跨卷移动（同 rel）后标签应保持, got %v（删源时被 removeTags 清掉了）", got)
	}
}

// TestTags_MigratedOnMoveToNewRel 移动到新路径（改名语义）标签应迁移到目标。
func TestTags_MigratedOnMoveToNewRel(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()
	env.enableVolumes(t, "default", "vol2")

	body := []byte("cross-volume-new-rel")
	env.upload(t, "alice", "old.bin", body, sha256Hex(body), 0)
	if err := env.svc.TagFiles("alice", []string{"old.bin"}, []string{"moved"}); err != nil {
		t.Fatalf("TagFiles: %v", err)
	}
	tnt := env.tenantFor("alice")

	if _, err := env.svc.MoveFile(context.Background(), MoveFileInput{
		Owner: "alice", From: "old.bin", To: "new.bin", FromVol: "default", ToVol: "vol2",
	}); err != nil {
		t.Fatalf("跨卷 MoveFile: %v", err)
	}

	if got := loadTagsFromStore(tnt, "new.bin"); len(got) != 1 || got[0] != "moved" {
		t.Fatalf("移动到新路径后目标应有标签, got %v", got)
	}
	if old := loadTagsFromStore(tnt, "old.bin"); len(old) != 0 {
		t.Fatalf("源路径标签应清理, got %v", old)
	}
}

// TestTags_CopyForceReplacesTargetTags **force 覆盖复制**：目标已是另一个文件（带自己的标签），
// `CopyFile(Force=true)` 后目标标签必须变成**源的标签**，不得残留旧目标的标签。
//
// 语义依据（与 #1662「覆盖写保留标签」区分）：覆盖写是「同一路径换内容」⇒ 标签属于文件
// 本身、应保留；而 force 复制是「**源的内容 + 源的属性**覆盖目标」⇒ 目标旧标签属于被替换
// 掉的那个文件，必须由源的标签替换（否则会出现「内容是 A、标签是 B 的」错配）。
func TestTags_CopyForceReplacesTargetTags(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()

	srcBody := []byte("force-copy-source")
	env.upload(t, "alice", "fsrc.txt", srcBody, sha256Hex(srcBody), 0)
	dstBody := []byte("force-copy-target")
	env.upload(t, "alice", "fdst.txt", dstBody, sha256Hex(dstBody), 0)

	if err := env.svc.TagFiles("alice", []string{"fsrc.txt"}, []string{"from-src"}); err != nil {
		t.Fatalf("源打标: %v", err)
	}
	if err := env.svc.TagFiles("alice", []string{"fdst.txt"}, []string{"old-dst"}); err != nil {
		t.Fatalf("目标打标: %v", err)
	}
	if _, err := env.svc.CopyFile(context.Background(), CopyFileInput{
		Owner: "alice", From: "fsrc.txt", To: "fdst.txt", Force: true,
	}); err != nil {
		t.Fatalf("force 复制: %v", err)
	}
	got := env.svc.tagsFor("alice", env.tenantFor("alice"), "fdst.txt")
	if len(got) != 1 || got[0] != "from-src" {
		t.Fatalf("force 复制后目标标签应为源的 [from-src]（不得残留 old-dst）, got %v", got)
	}
}
