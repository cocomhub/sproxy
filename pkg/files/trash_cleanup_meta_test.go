// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"context"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/testutil"
)

// findTrashPair 软删一个带 meta 的文件，返回主条目与同代 meta 条目的绝对路径。
func findTrashPair(t *testing.T, env *dirsEnv) (mainAbs, metaAbs string) {
	t.Helper()
	env.fileMeta = true
	env.enableWriteDefaults()
	const body = "hello-cleanup"
	cs := testutil.SHA256Hex([]byte(body))
	if _, err := env.svc.WriteFile(context.Background(), WriteFileInput{
		Owner: "alice", RemotePath: "a.txt", ExpectedChecksum: cs, ClientSize: int64(len(body)),
	}, strings.NewReader(body)); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if _, err := env.svc.DeleteFile(context.Background(), DeleteFileInput{
		Owner: "alice", RemotePath: "a.txt", ExpectedChecksum: cs, SoftDelete: true,
	}); err != nil {
		t.Fatalf("DeleteFile soft: %v", err)
	}
	tnt := env.tenantFor("alice")
	trashAbs, _ := tnt.Root().Abs("trash")
	flat := flattenRel("user/a.txt")
	dirAbs := filepath.Join(trashAbs, filepath.FromSlash(path.Dir(flat)))
	entries, err := os.ReadDir(dirAbs)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	base := path.Base(flat)
	for _, e := range entries {
		n := e.Name()
		if strings.HasPrefix(n, base+trashDeletedSuffix) {
			mainAbs = filepath.Join(dirAbs, n)
		}
		if strings.HasPrefix(n, base+trashMetaMarker+trashDeletedSuffix) {
			metaAbs = filepath.Join(dirAbs, n)
		}
	}
	if mainAbs == "" || metaAbs == "" {
		t.Fatalf("trash 应含主文件+meta 两条, main=%q meta=%q", mainAbs, metaAbs)
	}
	return mainAbs, metaAbs
}

// TestCleanupTrash_DoesNotDeleteMetaWhileMainAlive TTL 清理与 EmptyTrash 同为
// 「主数据先、meta 后」：meta 与主文件 mtime 可不同（mtime 是文件写入时间而非软删时间），
// 旧单遍 Walk 会先删已过期的 meta、留下未过期主文件 ⇒ 恢复后 sidecar 丢失/完整性失配。
func TestCleanupTrash_DoesNotDeleteMetaWhileMainAlive(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	mainAbs, metaAbs := findTrashPair(t, env)
	now := time.Now()
	if err := os.Chtimes(mainAbs, now, now); err != nil {
		t.Fatalf("Chtimes main: %v", err)
	}
	old := now.Add(-72 * time.Hour)
	if err := os.Chtimes(metaAbs, old, old); err != nil {
		t.Fatalf("Chtimes meta: %v", err)
	}
	cleaned, err := env.svc.CleanupTrash(context.Background(), "alice", 48*time.Hour)
	if err != nil {
		t.Fatalf("CleanupTrash: %v", err)
	}
	if cleaned != 0 {
		t.Fatalf("未过期主文件不应计数, got %d", cleaned)
	}
	if _, err := os.Stat(mainAbs); err != nil {
		t.Fatalf("未过期主文件应保留: %v", err)
	}
	if _, err := os.Stat(metaAbs); err != nil {
		t.Fatalf("主文件仍存在时不得删除同代 meta: %v", err)
	}
}

// TestCleanupTrash_CountsOnlyMainEntries 计数口径与 GET /api/trash / EmptyTrash 一致：
// 一次软删产生主文件 + meta 两个 trash 文件，但只计 1 条回收站条目。
func TestCleanupTrash_CountsOnlyMainEntries(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	mainAbs, metaAbs := findTrashPair(t, env)
	cleaned, err := env.svc.CleanupTrash(context.Background(), "alice", 0)
	if err != nil {
		t.Fatalf("CleanupTrash: %v", err)
	}
	if cleaned != 1 {
		t.Fatalf("一次软删只应计数 1 条, got %d", cleaned)
	}
	for _, abs := range []string{mainAbs, metaAbs} {
		if _, err := os.Stat(abs); !os.IsNotExist(err) {
			t.Fatalf("TTL=0 应清掉 %s: %v", filepath.Base(abs), err)
		}
	}
}
