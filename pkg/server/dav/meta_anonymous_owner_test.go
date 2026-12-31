// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package dav

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/rootfs"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestDavMetaFS_AnonymousOwnerUsesFileService 锁定未认证（owner 为空 → anonymous 租户）
// 的 DAV 写面也必须走 files.Service 统一内核：旧实现 deleteViaFileService/makeDirViaFileService/
// renameViaFileService 均以 `owner == ""` 提前回落裸 FS ⇒ 匿名租户 DELETE/MKCOL/MOVE 不释放配额、
// 不迁移 checksum 台账、不产生 mkdir/rmdir 事件。
func TestDavMetaFS_AnonymousOwnerUsesFileService(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root, _ := newTestRoot(t)
	tnt := newTestTenant(t, root, "alice")
	pool := quota.NewPool(0)
	scope := pool.Scope("user", 0)
	sink := &davTestEventSink{}
	ledger := &davTestChecksumStore{data: map[string]string{}}
	fsvc, err := files.New(davTestTenantResolver{tnt: tnt},
		files.WithQuota(davQuotaScopeProvider(func(_, _ string) *quota.Scope { return scope })),
		files.WithChecksumLedger(davTestChecksumProvider{store: ledger}),
		files.WithEventSink(sink),
	)
	if err != nil {
		t.Fatalf("files.New: %v", err)
	}
	d := &davMetaFS{
		FS:    syncpkg.NewPrefixFS(rootfs.New(tnt.Root()), tnt.UserRoot()+"/"),
		deps:  Deps{Logger: testLogger(), FileService: func() *files.Service { return fsvc }},
		owner: "",
		root:  tnt.Root(),
	}
	if err := d.WriteFile(ctx, syncpkg.LogicalKey{}, "a.txt", strings.NewReader("hello"), 5, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if got := scope.Usage(); got != 5 {
		t.Fatalf("前置配额用量=%d want 5", got)
	}
	if rerr := d.Rename(ctx, "a.txt", "b.txt"); rerr != nil {
		t.Fatalf("Rename: %v", rerr)
	}
	renamed := false
	for k := range ledger.GetAll() {
		if strings.Contains(k, "b.txt") {
			renamed = true
		}
	}
	if !renamed {
		t.Errorf("匿名 Rename 应走 files.Service 并迁移 checksum 台账，got %v", ledger.GetAll())
	}
	if merr := d.MakeDir(ctx, "docs"); merr != nil {
		t.Fatalf("MakeDir: %v", merr)
	}
	if !sink.has(files.EventMkdir) {
		t.Errorf("匿名 MakeDir 应走 files.Service 并产生 mkdir 事件，got %v", sink.actions)
	}
	sink.actions = nil
	if derr := d.Delete(ctx, "docs"); derr != nil {
		t.Fatalf("Delete dir: %v", derr)
	}
	if !sink.has(files.EventRmdir) {
		t.Errorf("匿名目录 Delete 应走 files.Service 并产生 rmdir 事件，got %v", sink.actions)
	}
	if derr := d.Delete(ctx, "b.txt"); derr != nil {
		t.Fatalf("Delete file: %v", derr)
	}
	if got := scope.Usage(); got != 0 {
		t.Errorf("匿名 Delete 后配额用量=%d want 0（裸 FS 回落未释放）", got)
	}
	if _, serr := d.root.Stat("user/b.txt"); !os.IsNotExist(serr) {
		t.Errorf("匿名 Delete 后文件应删除: %v", serr)
	}
}
