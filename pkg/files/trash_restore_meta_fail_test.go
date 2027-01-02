// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"context"
	"os"
	"path"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/testutil"
)

// TestTrash_RestoreMetaFailureIsReportedAndMainRolledBack 恢复主文件后同代 sidecar
// 搬回失败不得静默返回成功：必须报错并把主文件回滚回收站（保持条目完整可重试）。
func TestTrash_RestoreMetaFailureIsReportedAndMainRolledBack(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.fileMeta = true
	env.enableWriteDefaults()
	tnt := env.tenantFor("alice")
	if tnt == nil || tnt.Root() == nil {
		t.Fatal("tenant 不可用")
	}
	root := tnt.Root()
	content := "restore-meta-failure"
	ctx := context.Background()
	if _, err := env.svc.WriteFile(ctx, WriteFileInput{
		Owner: "alice", RemotePath: "a.txt", ExpectedChecksum: testutil.SHA256Hex([]byte(content)), ClientSize: int64(len(content)),
	}, strings.NewReader(content)); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if _, err := env.svc.DeleteFile(ctx, DeleteFileInput{
		Owner: "alice", RemotePath: "a.txt", ExpectedChecksum: testutil.SHA256Hex([]byte(content)), SoftDelete: true,
	}); err != nil {
		t.Fatalf("DeleteFile soft: %v", err)
	}
	// 定位回收站主条目名。
	flat := flattenRel("user/a.txt")
	trashDir := path.Join("trash", path.Dir(flat))
	dirAbs, ok := root.Abs(trashDir)
	if !ok {
		t.Fatal("Abs(trash dir)")
	}
	entries, err := os.ReadDir(dirAbs)
	if err != nil {
		t.Fatalf("ReadDir(trash): %v", err)
	}
	base := path.Base(flat) + trashDeletedSuffix
	trashName := ""
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), base) && !strings.Contains(e.Name(), trashMetaMarker) {
			trashName = e.Name()
			break
		}
	}
	if trashName == "" {
		t.Fatal("回收站缺主条目")
	}
	trashRel := path.Join(trashDir, trashName)
	// 在 meta 目标位置制造目录冲突，令 sidecar 搬回必然失败。
	metaRel := meta.MetaPath("user/a.txt")
	metaAbs, ok := root.Abs(metaRel)
	if !ok {
		t.Fatal("Abs(meta path)")
	}
	if mkErr := os.MkdirAll(metaAbs, 0o755); mkErr != nil {
		t.Fatalf("MkdirAll(meta target): %v", mkErr)
	}

	err = env.svc.RestoreTrash(ctx, "alice", trashRel)
	if err == nil {
		t.Fatal("meta sidecar 搬回失败必须报错（不得静默恢复成功）")
	}
	if _, serr := root.Stat("user/a.txt"); serr == nil {
		t.Fatal("meta 搬回失败后主文件应回滚回收站，不得留在 user/")
	}
	if _, serr := root.Stat(trashRel); serr != nil {
		t.Fatalf("主文件应回到回收站原条目（可修复后重试）: %v", serr)
	}
}
