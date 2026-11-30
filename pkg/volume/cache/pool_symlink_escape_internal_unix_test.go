// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package cache

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// TestPool_EntryPathSymlinkEscapeRejected_Unix 锁定条目路径上的符号链接逃逸被围栏拒绝：
//
//   - 条目路径的中间段 `<volume>/o`（布局 v1 物理名 = `<卷名>/<relPath>`）被换成指向池外的
//     符号链接后，直接经盘根句柄 `OpenFile` 建条目文件必须失败（os.Root 不允许任何路径分量
//     经符号链接逃逸根）——这是句柄围栏的直接证据；
//   - 端到端 `BeginWrite` 同样失败（目录项探测识别出中间路径不是目录）；
//   - 反向对照：staging 中间文件落在**独立的** `.sproxy-staging/<volume>/...` 命名空间
//     （`.sproxy-staging/v/o/...`），不经过条目路径上的 `v/o` 分量，因此创建成功且必须落在
//     **盘根内**，池外目录保持为空。
//
// 第二个对照同时说明：不能拿 `createStaging` 去证明「条目路径的符号链接被拒绝」（它压根不
// 解引用条目路径）——那条围栏由本用例的 OpenFile 断言与 staging 命名空间用例分别覆盖。
func TestPool_EntryPathSymlinkEscapeRejected_Unix(t *testing.T) {
	t.Parallel()
	p, _, _, root := newInternalRebuildPool(t, "v")
	outside := t.TempDir()
	linkDir := filepath.Join(root, "v", "o")
	if err := os.MkdirAll(linkDir, 0o700); err != nil {
		t.Fatalf("MkdirAll(v/o): %v", err)
	}
	if err := os.Remove(linkDir); err != nil {
		t.Fatalf("remove v/o: %v", err)
	}
	if err := os.Symlink(outside, linkDir); err != nil {
		t.Fatalf("symlink v/o: %v", err)
	}
	ref := EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	handle := p.roots[0].h

	// 围栏直接证据：条目路径上的文件创建不得经符号链接落到池外。
	if f, err := handle.OpenFile(ref.LocalName(), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600); err == nil {
		_ = f.Close()
		t.Fatal("os.Root 必须拒绝经条目路径符号链接逃逸的文件创建")
	}
	if _, err := p.BeginWrite(ref, 1); err == nil {
		t.Fatal("BeginWrite 必须拒绝经条目路径符号链接逃逸的条目")
	}

	// 对照：staging 中间文件不经过条目路径 ⇒ 正常创建，且必须落在盘根内。
	stagedRel, f, err := createStaging(handle, ref.LocalName())
	if err != nil {
		t.Fatalf("staging 中间文件不应经过条目路径的符号链接: %v", err)
	}
	_ = f.Close()
	t.Cleanup(func() { _ = handle.Remove(stagedRel) })
	if _, serr := handle.Lstat(stagedRel); serr != nil {
		t.Fatalf("staging 中间文件必须落在盘根内: %v", serr)
	}
	if _, oerr := os.Lstat(filepath.Join(outside, filepath.FromSlash(stagedRel))); !errors.Is(oerr, fs.ErrNotExist) {
		t.Fatalf("staging 中间文件不得写到池外: %v", oerr)
	}
	if entries, derr := os.ReadDir(outside); derr != nil || len(entries) != 0 {
		t.Fatalf("池外目录不得出现任何文件: entries=%v err=%v", entries, derr)
	}
	if _, ok := p.Lookup(ref); ok {
		t.Fatal("逃逸路径不得产生可命中条目")
	}
}

// TestPool_StagingNamespaceSymlinkEscapeRejected_Unix 锁定围栏对 **staging 命名空间自身**的
// 约束：`.sproxy-staging/o` 被换成指向池外的符号链接时，中间文件创建（MkdirAll/OpenFile）
// 必须被 os.Root 拒绝——中间文件同样不得逃逸根。
func TestPool_StagingNamespaceSymlinkEscapeRejected_Unix(t *testing.T) {
	t.Parallel()
	p, _, _, root := newInternalRebuildPool(t, "v")
	outside := t.TempDir()
	stagingDir := filepath.Join(root, stagingNamespace)
	if err := os.MkdirAll(stagingDir, 0o700); err != nil {
		t.Fatalf("MkdirAll(staging): %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(stagingDir, "o")); err != nil {
		t.Fatalf("symlink staging/o: %v", err)
	}

	if _, f, err := createStaging(p.roots[0].h, "o/user/a"); err == nil {
		_ = f.Close()
		t.Fatal("os.Root 必须拒绝经 staging 路径符号链接逃逸的中间文件创建")
	}
	if entries, derr := os.ReadDir(outside); derr != nil || len(entries) != 0 {
		t.Fatalf("池外目录不得出现任何文件: entries=%v err=%v", entries, derr)
	}
}
