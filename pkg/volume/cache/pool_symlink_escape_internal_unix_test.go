// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package cache

import (
	"os"
	"path/filepath"
	"testing"
)

// TestPool_IntermediateSymlinkWriteRejected_Unix 锁定「中间目录被换成指向池外的符号链接」时
// 写路径不得逃逸：
//
//   - 直接经盘根句柄建中间文件（绕过 probeConflict 的目录项判定）也必须被 os.Root 拒绝——
//     这是句柄围栏对「任何路径分量」的保证；
//   - 端到端 BeginWrite 同样失败（目录项探测先一步识别出中间路径不是目录）；
//   - 池外目录必须保持为空（没有任何文件被写到根外）。
//
// Windows 建符号链接需特权，故只在非 Windows 生效。
func TestPool_IntermediateSymlinkWriteRejected_Unix(t *testing.T) {
	t.Parallel()
	p, _, _, root := newInternalRebuildPool(t, "v")
	outside := t.TempDir()
	linkDir := filepath.Join(root, "o")
	if err := os.MkdirAll(linkDir, 0o700); err != nil {
		t.Fatalf("MkdirAll(o): %v", err)
	}
	if err := os.Remove(linkDir); err != nil {
		t.Fatalf("remove o: %v", err)
	}
	if err := os.Symlink(outside, linkDir); err != nil {
		t.Fatalf("symlink o: %v", err)
	}
	ref := EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}

	if _, f, err := createStaging(p.roots[0].h, ref.LocalName()); err == nil {
		_ = f.Close()
		t.Fatal("os.Root 必须拒绝经中间符号链接逃逸的中间文件创建")
	}
	if _, err := p.BeginWrite(ref, 1); err == nil {
		t.Fatal("BeginWrite 必须拒绝经中间符号链接逃逸的条目")
	}
	if entries, derr := os.ReadDir(outside); derr != nil || len(entries) != 0 {
		t.Fatalf("池外目录不得出现任何文件: entries=%v err=%v", entries, derr)
	}
	if _, ok := p.Lookup(ref); ok {
		t.Fatal("逃逸路径不得产生可命中条目")
	}
}
