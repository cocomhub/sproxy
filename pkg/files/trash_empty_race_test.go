// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// trash_empty_race_test.go 钉住「清空回收站不得删掉并发软删除的新条目」（2026-12-04 竞态审计）。
//
// 形态：EmptyTrash = WalkDir 快照 → 逐条删 → 收尾清目录。收尾若用 `RemoveAll(trashAbs)`，
// 会把快照之后并发写进 trash 的条目（其原文件已被 rename 走 ⇒ 这是**唯一副本**）一起删掉。
// 判据：收尾只能删**空**目录（`os.Remove`，非空即停）。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestPruneEmptyTrashDirs_KeepsConcurrentEntry 模拟「快照后被写进 trash 的新条目」：
// 上方目录链因这条新条目而**非空** ⇒ 一个都不许删，新条目必须完好。
func TestPruneEmptyTrashDirs_KeepsConcurrentEntry(t *testing.T) {
	t.Parallel()
	trash := filepath.Join(t.TempDir(), "trash")
	deep := filepath.Join(trash, "a", "b")
	if err := os.MkdirAll(deep, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	// 并发软删除写入的新条目（快照里没有它）。
	fresh := filepath.Join(deep, "new.__deleted__1234")
	if err := os.WriteFile(fresh, []byte("keep me"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	pruneEmptyTrashDirs(trash)

	if _, err := os.Stat(fresh); err != nil {
		t.Fatalf("并发写入的回收站条目不得被清空动作删除（数据永久丢失）: %v", err)
	}
	if _, err := os.Stat(deep); err != nil {
		t.Fatalf("非空目录必须保留: %v", err)
	}
}

// TestPruneEmptyTrashDirs_RemovesEmptyTree 钉住既有语义不回归：确实变空的目录链要被收干净。
func TestPruneEmptyTrashDirs_RemovesEmptyTree(t *testing.T) {
	t.Parallel()
	trash := filepath.Join(t.TempDir(), "trash")
	deep := filepath.Join(trash, "a", "b", "c")
	if err := os.MkdirAll(deep, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	pruneEmptyTrashDirs(trash)
	if _, err := os.Stat(trash); !os.IsNotExist(err) {
		t.Fatalf("全空的回收站目录链应被删净，stat err=%v", err)
	}
}

// TestEmptyTrash_CallSiteDoesNotRemoveAll 是**调用点**断言（helper 单测保护不了它）：
// `emptyTrashAt` 收尾必须走 `pruneEmptyTrashDirs`（只删空目录），不得退回 `os.RemoveAll`。
//
// 教训（本轮实测）：只测 `pruneEmptyTrashDirs` 时，把调用点改回 `os.RemoveAll` **仍然全绿**。
func TestEmptyTrash_CallSiteDoesNotRemoveAll(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("trash.go")
	if err != nil {
		t.Fatalf("读取 trash.go: %v", err)
	}
	src := string(data)
	if strings.Contains(src, "os.RemoveAll(trashAbs)") {
		t.Fatal("emptyTrashAt 不得用 os.RemoveAll(trashAbs)：会删掉并发软删除写进 trash 的唯一副本")
	}
	if !strings.Contains(src, "pruneEmptyTrashDirs(trashAbs)") {
		t.Fatal("emptyTrashAt 收尾必须调用 pruneEmptyTrashDirs（只删空目录）")
	}
}
