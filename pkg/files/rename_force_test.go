// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// rename_force_test.go 钉住 `mv -f`（RenameFileInput.Force）的语义：
// 显式允许覆盖已存在的目标，且**目标的旧衍生数据不得"继承"给新文件**。
//
// 为什么需要清理而不是只改内容：tags（`meta/tags/<sha256(rel)>`）与 version
// （`version/<owner>/<rel>/`）都是**按 rel 键**存储的。rename 覆盖后 rel 不变，
// 旧标签/旧版本会自动"属于"新文件 ⇒ 用户看到的是"复制来的文件带着前一个文件的标签
// 和历史版本"。checksum 台账与 meta sidecar 则随 rename 自然刷新，无需单独处理。
//
// 安全前提：409 门禁原本承担「不让 rename 静默覆盖」的职责；force 是**用户显式**要求
// 覆盖，且调用方已在 RenameFile 入口对 from/to 两个 rel 取锁（同 rel 并发操作先 409），
// 故不引入新的 TOCTOU 窗口。

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// TestRenameFile_ForceOverwritesTarget 默认 409；Force=true 时覆盖内容并清理旧衍生数据。
func TestRenameFile_ForceOverwritesTarget(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()
	tnt := env.tenantFor("alice")

	oldBody := []byte("OLD-TARGET-CONTENT")
	newBody := []byte("NEW-SOURCE-CONTENT")
	env.upload(t, "alice", "target.txt", oldBody, sha256Hex(oldBody), 0)
	env.upload(t, "alice", "source.txt", newBody, sha256Hex(newBody), 0)
	if err := env.svc.TagFiles("alice", []string{"target.txt"}, []string{"stale-tag"}); err != nil {
		t.Fatalf("打标 target: %v", err)
	}
	if err := env.svc.TagFiles("alice", []string{"source.txt"}, []string{"source-tag"}); err != nil {
		t.Fatalf("打标 source: %v", err)
	}

	// 手工造 target 的**历史版本**（普通 Upload 不走 versioning，故直接摆一个版本文件）：
	// 覆盖时若不清理，`renameVersionDirs` 会把 source（无版本）→target 改名失败，
	// 旧版本原地残留 ⇒ 看起来像新文件的历史。
	if verDir, ok := tnt.FeatureRel("version", "target.txt"); ok {
		if abs, aok := tnt.Root().Abs(verDir); aok {
			if err := os.MkdirAll(filepath.FromSlash(abs), 0o755); err != nil {
				t.Fatalf("mkdir 版本目录: %v", err)
			}
			if err := os.WriteFile(filepath.Join(filepath.FromSlash(abs), "123"), []byte("v"), 0o644); err != nil {
				t.Fatalf("写版本文件: %v", err)
			}
		}
	}

	// ① 默认（不带 Force）：目标已存在 ⇒ 409，内容不变。
	if _, err := env.svc.RenameFile(context.Background(), RenameFileInput{
		Owner: "alice", From: "source.txt", To: "target.txt", ExpectedChecksum: sha256Hex(newBody),
	}); err == nil {
		t.Fatal("目标已存在且未指定 Force 时应 409")
	}
	if got := env.readFile(t, "alice", "user/target.txt"); string(got) != string(oldBody) {
		t.Fatalf("409 时目标内容不应变，got %q", got)
	}

	// ② Force=true：覆盖成功，目标内容变为源内容。
	if _, err := env.svc.RenameFile(context.Background(), RenameFileInput{
		Owner: "alice", From: "source.txt", To: "target.txt", ExpectedChecksum: sha256Hex(newBody),
		Force: true,
	}); err != nil {
		t.Fatalf("Force 覆盖应成功: %v", err)
	}
	if got := env.readFile(t, "alice", "user/target.txt"); string(got) != string(newBody) {
		t.Fatalf("覆盖后目标内容应为源内容，got %q", got)
	}

	// ③ 目标的**旧标签**必须被清理（不得"继承"给新文件）。
	gotTags := loadTagsFromStore(tnt, "target.txt")
	if len(gotTags) != 1 || gotTags[0] != "source-tag" {
		t.Fatalf("覆盖后目标标签应为源的 [source-tag]（旧 stale-tag 必须清理），got %v", gotTags)
	}

	// ④ 目标的旧历史版本必须被清理（源无版本 ⇒ 覆盖后 target 不应"继承"旧文件的历史）。
	if n := countVersionEntries(t, env, "target.txt"); n != 0 {
		t.Fatalf("覆盖后目标不应保留旧文件的历史版本，got %d 个", n)
	}
}

// TestRenameFile_ForceWithoutTargetUnchanged 目标不存在时 Force 不影响正常改名。
func TestRenameFile_ForceWithoutTargetUnchanged(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()
	body := []byte("plain-rename")
	env.upload(t, "alice", "a.txt", body, sha256Hex(body), 0)

	if _, err := env.svc.RenameFile(context.Background(), RenameFileInput{
		Owner: "alice", From: "a.txt", To: "b.txt", ExpectedChecksum: sha256Hex(body), Force: true,
	}); err != nil {
		t.Fatalf("目标不存在时 Force 应等价普通改名: %v", err)
	}
	if got := env.readFile(t, "alice", "user/b.txt"); string(got) != string(body) {
		t.Fatalf("改名后内容不变，got %q", got)
	}
}

// countVersionEntries 统计某 rel 在 owner 视图各卷上的历史版本文件数。
func countVersionEntries(t *testing.T, env *dirsEnv, rel string) int {
	t.Helper()
	total := 0
	for _, loc := range env.svc.versionDirLocations("alice", rel) {
		verDir, ok := loc.Tenant.FeatureRel("version", rel)
		if !ok {
			continue
		}
		abs, aok := loc.Tenant.Root().Abs(verDir)
		if !aok {
			continue
		}
		entries, err := os.ReadDir(filepath.FromSlash(abs))
		if err != nil {
			continue
		}
		total += len(entries)
	}
	return total
}

// TestClearOverwrittenDerived_RemovesTagsAndVersions 直接钉住清理职责本身
// （端到端路径无法可靠造历史版本：普通 Upload 不走 versioning，只有分块完成才走）。
func TestClearOverwrittenDerived_RemovesTagsAndVersions(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()
	tnt := env.tenantFor("alice")
	body := []byte("victim")
	env.upload(t, "alice", "victim.txt", body, sha256Hex(body), 0)
	if err := env.svc.TagFiles("alice", []string{"victim.txt"}, []string{"old"}); err != nil {
		t.Fatalf("打标: %v", err)
	}
	if got := loadTagsFromStore(tnt, "victim.txt"); len(got) != 1 {
		t.Fatalf("前置：应有标签, got %v", got)
	}
	// 手工造一个历史版本目录（模拟"被覆盖目标存在旧版本"）。
	verDir, ok := tnt.FeatureRel("version", "victim.txt")
	if !ok {
		t.Fatal("FeatureRel(version) 失败")
	}
	abs, aok := tnt.Root().Abs(verDir)
	if !aok {
		t.Fatal("Abs 失败")
	}
	if err := os.MkdirAll(filepath.FromSlash(abs), 0o755); err != nil {
		t.Fatalf("mkdir 版本目录: %v", err)
	}
	if err := os.WriteFile(filepath.Join(filepath.FromSlash(abs), "123"), []byte("v"), 0o644); err != nil {
		t.Fatalf("写版本文件: %v", err)
	}

	env.svc.clearOverwrittenDerived("alice", "user/victim.txt", env.svc.rt.logger())

	if got := loadTagsFromStore(tnt, "victim.txt"); len(got) != 0 {
		t.Fatalf("清理后标签应为空, got %v", got)
	}
	if entries, err := os.ReadDir(filepath.FromSlash(abs)); err == nil && len(entries) != 0 {
		t.Fatalf("清理后版本目录应为空, got %d 项", len(entries))
	}
}
