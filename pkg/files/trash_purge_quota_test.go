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

	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/testutil"
)

// TestPurgeTrashEntry_ReleasesMetaQuota 单条永久删除必须同时释放主文件与同代 meta
// sidecar 的配额（EmptyTrash 对两条分别释放；Purge 只删 meta 不释放 ⇒ meta 桶配额泄漏）。
func TestPurgeTrashEntry_ReleasesMetaQuota(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.fileMeta = true
	env.enableWriteDefaults()
	tnt := env.tenantFor("alice")
	if tnt == nil || tnt.Root() == nil {
		t.Fatal("tenant 不可用")
	}
	root := tnt.Root()
	cs := testutil.SHA256Hex([]byte("hello"))
	if _, err := env.svc.WriteFile(context.Background(), WriteFileInput{
		Owner: "alice", RemotePath: "a.txt", ExpectedChecksum: cs, ClientSize: 5,
	}, strings.NewReader("hello")); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	mrel := meta.MetaPath("user/a.txt")
	metaScope := env.quotaScopeFor("alice", mrel)
	if metaScope == nil {
		t.Fatal("前置：meta 桶配额 Scope 不可用")
	}
	metaScope.Adjust(0, int64(len("test-meta")))
	if got := metaScope.Usage(); got != int64(len("test-meta")) {
		t.Fatalf("前置 meta Usage=%d", got)
	}
	if _, err := env.svc.DeleteFile(context.Background(), DeleteFileInput{
		Owner: "alice", RemotePath: "a.txt", ExpectedChecksum: cs, SoftDelete: true,
	}); err != nil {
		t.Fatalf("DeleteFile soft: %v", err)
	}

	trashAbs, ok := root.Abs("trash")
	if !ok {
		t.Fatal("trash 根不可用")
	}
	flat := flattenRel("user/a.txt")
	dirAbs := filepath.Join(trashAbs, filepath.FromSlash(path.Dir(flat)))
	entries, err := os.ReadDir(dirAbs)
	if err != nil {
		t.Fatalf("ReadDir trash: %v", err)
	}
	trashRel := ""
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), path.Base(flat)+trashDeletedSuffix) && !strings.Contains(e.Name(), trashMetaMarker) {
			trashRel = trashPrefix + filepath.ToSlash(path.Dir(flat)) + "/" + e.Name()
			break
		}
	}
	if trashRel == "" {
		t.Fatal("trash 缺主文件条目")
	}
	if err := env.svc.PurgeTrashEntry(context.Background(), "alice", "", trashRel); err != nil {
		t.Fatalf("PurgeTrashEntry: %v", err)
	}
	if got := metaScope.Usage(); got != 0 {
		t.Fatalf("PurgeTrashEntry 后 meta Usage=%d want 0（未释放 meta sidecar 配额）", got)
	}
}

// TestPurgeTrashEntry_DeleteFailureKeepsQuota 删除失败时不得先释放配额（否则重试会重复释放
// 造成配额低估，且文件仍在盘上却被当成已删除）。
func TestPurgeTrashEntry_DeleteFailureKeepsQuota(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()
	tnt := env.tenantFor("alice")
	if tnt == nil || tnt.Root() == nil {
		t.Fatal("tenant 不可用")
	}
	root := tnt.Root()
	flat := flattenRel("user/a.txt")
	trashRel := trashPrefix + filepath.ToSlash(path.Dir(flat)) + "/" + path.Base(flat) + trashDeletedSuffix + "123"
	abs, ok := root.Abs(trashRel)
	if !ok {
		t.Fatal("trash 路径不可用")
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(abs, "child"), []byte("x"), 0o644); err != nil {
		t.Fatalf("WriteFile child: %v", err)
	}
	scope := env.quotaScopeFor("alice", "user/a.txt")
	if scope == nil {
		t.Fatal("前置：user 桶配额 Scope 不可用")
	}
	scope.Adjust(0, 10000)
	before := scope.Usage()
	if err := env.svc.PurgeTrashEntry(context.Background(), "alice", "", trashRel); err == nil {
		t.Fatal("非空目录删除应失败")
	}
	if got := scope.Usage(); got != before {
		t.Fatalf("删除失败后 Usage=%d want %d（不得先释放配额）", got, before)
	}
}
