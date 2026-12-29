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

	"github.com/cocomhub/sproxy/pkg/testutil"
)

// TestTrash_RestoreEntryInDirContainingDeletedSuffix 用户目录名可含 `.__deleted__`
// （合法段名）：条目解析必须用最后一个 `.__deleted__` 后缀；旧实现按首个后缀截断，
// 把原 rel 错解析成目录前缀（恢复目标错位/失败）。
func TestTrash_RestoreEntryInDirContainingDeletedSuffix(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	tnt := env.tenantFor("alice")
	root := tnt.Root()
	userAbs, _ := root.Abs("user")
	dir := "foo.__deleted__dir"
	if err := os.MkdirAll(filepath.Join(userAbs, dir), 0o755); err != nil {
		t.Fatal(err)
	}
	rel := dir + "/a.txt"
	const body = "in-suffix-dir"
	if err := os.WriteFile(filepath.Join(userAbs, filepath.FromSlash(rel)), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cs := testutil.SHA256Hex([]byte(body))
	if _, err := env.svc.DeleteFile(context.Background(), DeleteFileInput{
		Owner: "alice", RemotePath: rel, ExpectedChecksum: cs, SoftDelete: true,
	}); err != nil {
		t.Fatalf("soft delete: %v", err)
	}
	flat := flattenRel("user/" + rel)
	dirAbs, ok := root.Abs(path.Join("trash", path.Dir(flat)))
	if !ok {
		t.Fatal("trash Abs failed")
	}
	entries, err := os.ReadDir(dirAbs)
	if err != nil {
		t.Fatalf("ReadDir trash dir: %v", err)
	}
	trashRel := ""
	prefix := path.Base(flat) + trashDeletedSuffix
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), prefix) && !strings.Contains(e.Name(), trashMetaMarker) {
			trashRel = trashPrefix + path.Dir(flat) + "/" + e.Name()
			break
		}
	}
	if trashRel == "" {
		t.Fatal("trash 缺主条目")
	}
	if rerr := env.svc.RestoreTrash(context.Background(), "alice", trashRel); rerr != nil {
		t.Fatalf("RestoreTrash: %v", rerr)
	}
	got, err := os.ReadFile(filepath.Join(userAbs, dir, "a.txt"))
	if err != nil || string(got) != body {
		t.Fatalf("恢复后应回原路径 %s（got=%q err=%v）", rel, got, err)
	}
}
