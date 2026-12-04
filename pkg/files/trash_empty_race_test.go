// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// trash_empty_race_test.go 钉住「清空回收站不得删掉并发软删除的新条目」（2026-12-04 竞态审计）。
//
// 形态：EmptyTrash = WalkDir 快照 → 逐条删 → 收尾清目录。收尾若用 `RemoveAll(trashAbs)`，
// 会把快照之后并发写进 trash 的条目（其原文件已被 rename 走 ⇒ 这是**唯一副本**）一起删掉。
// 判据：收尾只能删**空**目录（`os.Remove`，非空即停）。

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/testutil"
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

// TestEmptyTrash_CountsOnlyMainEntries 计数口径必须与 `GET /api/trash` 一致：meta sidecar
// 不列、也不计（一次软删会产生「主文件 + meta」两个 trash 文件）。
func TestEmptyTrash_CountsOnlyMainEntries(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	tnt := env.tenantFor("alice")
	userAbs, _ := tnt.Root().Abs("user")
	if err := os.MkdirAll(userAbs, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(userAbs, "cnt.txt"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := env.svc.DeleteFile(context.Background(), DeleteFileInput{
		Owner: "alice", RemotePath: "cnt.txt", ExpectedChecksum: testutil.SHA256Hex([]byte("x")), SoftDelete: true,
	}); err != nil {
		t.Fatalf("软删: %v", err)
	}
	// 手工补一条**同代 meta sidecar**（可信卷软删会随主文件一起进 trash）：它不计入条目数。
	trashAbs, _ := tnt.Root().Abs("trash")
	mainName, mainDir := findMainTrashEntry(t, trashAbs)
	idx := strings.LastIndex(mainName, trashDeletedSuffix)
	if idx < 0 {
		t.Fatalf("主条目名不含软删后缀: %q", mainName)
	}
	metaName := mainName[:idx] + trashMetaMarker + mainName[idx:]
	if err := os.WriteFile(filepath.Join(mainDir, metaName), []byte("m"), 0o644); err != nil {
		t.Fatalf("写 meta sidecar: %v", err)
	}

	n, err := env.svc.EmptyTrash(context.Background(), "alice")
	if err != nil {
		t.Fatalf("EmptyTrash: %v", err)
	}
	if n != 1 {
		t.Fatalf("一次软删应计 1 条（meta sidecar 不计），got %d", n)
	}
	if left, _ := os.ReadDir(trashAbs); len(left) != 0 {
		t.Fatalf("清空后 trash 应空（含 sidecar），got %d", len(left))
	}
	n2, err := env.svc.EmptyTrash(context.Background(), "alice")
	if err != nil {
		t.Fatalf("EmptyTrash(2nd): %v", err)
	}
	if n2 != 0 {
		t.Fatalf("空回收站应计 0 条，got %d", n2)
	}
}

// findMainTrashEntry 返回 trash 树下**主条目**的文件名与其所在目录（跳过 meta sidecar/目录）。
func findMainTrashEntry(t *testing.T, trashAbs string) (name, dir string) {
	t.Helper()
	_ = filepath.WalkDir(trashAbs, func(p string, d os.DirEntry, werr error) error {
		if werr != nil || d.IsDir() || name != "" {
			return nil
		}
		if strings.Contains(d.Name(), trashMetaMarker+trashDeletedSuffix) {
			return nil
		}
		name, dir = d.Name(), filepath.Dir(p)
		return nil
	})
	if name == "" {
		t.Fatalf("未找到主条目（trash=%s）", trashAbs)
	}
	return name, dir
}
