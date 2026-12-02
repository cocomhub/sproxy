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
