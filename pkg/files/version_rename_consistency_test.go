// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// version_rename_consistency_test.go 钉住「版本随文件改名/移动保持一致」
// （2026-12 用户要求「增删查改后依旧准确无误」）。
//
// 版本桶按**路径**存储（`version/<owner>/<rel>/<id>`），而 rename/move 目前没有迁移
// 版本的代码 ⇒ 改名后：
//   - 新路径查历史版本 = 空（用户以为版本丢了）；
//   - 旧路径的版本成为**孤儿**（只能等 `versioning.retention` 按龄清理）。
//
// 本文件先固化**期望语义**（版本跟随文件），再据结果决定修复或显式文档化。

import (
	"context"
	"net/http"
	"testing"
)

// TestVersion_FollowsRename 改名后历史版本应可在**新路径**查到。
func TestVersion_FollowsRename(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.svc = newMinimalService(t, env, WithVersioning(testVersioning{enabled: true}))

	writeUserFile(t, env, "alice", "user/a.txt", "v1")
	v2 := []byte("v2")
	if rr := env.upload(t, "alice", "a.txt", v2, sha256Hex(v2), 0); rr.Code != http.StatusOK {
		t.Fatalf("版本化覆盖应 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if entries, err := env.svc.CollectVersionEntries("alice", "a.txt"); err != nil || len(entries) != 1 {
		t.Fatalf("前置：旧路径应有 1 个版本, got %d err=%v", len(entries), err)
	}

	if _, err := env.svc.RenameFile(context.Background(), RenameFileInput{
		Owner: "alice", From: "a.txt", To: "b.txt", ExpectedChecksum: sha256Hex(v2),
	}); err != nil {
		t.Fatalf("RenameFile: %v", err)
	}

	after, err := env.svc.CollectVersionEntries("alice", "b.txt")
	if err != nil {
		t.Fatalf("CollectVersionEntries(新路径): %v", err)
	}
	if len(after) != 1 {
		t.Fatalf("改名后新路径应继承 1 个历史版本, got %d（版本未随改名迁移）", len(after))
	}
}

// TestVersion_FollowsDirRename 目录改名后，其**子树内文件**的历史版本也应随迁移。
// （`version/<owner>/<dirRel>/<file>/<id>` 整棵随 `version/<owner>/<dirRel>` 改名。）
func TestVersion_FollowsDirRename(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.svc = newMinimalService(t, env, WithVersioning(testVersioning{enabled: true}))

	writeUserFile(t, env, "alice", "user/dir/a.txt", "v1")
	v2 := []byte("v2")
	if rr := env.upload(t, "alice", "dir/a.txt", v2, sha256Hex(v2), 0); rr.Code != http.StatusOK {
		t.Fatalf("版本化覆盖应 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if entries, err := env.svc.CollectVersionEntries("alice", "dir/a.txt"); err != nil || len(entries) != 1 {
		t.Fatalf("前置：目录内文件应有 1 个版本, got %d err=%v", len(entries), err)
	}

	if _, err := env.svc.RenameFile(context.Background(), RenameFileInput{
		Owner: "alice", From: "dir", To: "dir2",
	}); err != nil {
		t.Fatalf("目录改名: %v", err)
	}

	after, err := env.svc.CollectVersionEntries("alice", "dir2/a.txt")
	if err != nil {
		t.Fatalf("CollectVersionEntries(dir2/a.txt): %v", err)
	}
	if len(after) != 1 {
		t.Fatalf("目录改名后子树内文件的版本应随迁移, got %d", len(after))
	}
	// 旧路径不应再有版本（整棵已搬走）。
	if old, _ := env.svc.CollectVersionEntries("alice", "dir/a.txt"); len(old) != 0 {
		t.Fatalf("旧目录路径不应残留版本, got %d", len(old))
	}
}
