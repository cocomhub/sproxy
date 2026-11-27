// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package cache_test

import (
	"os"
	"path/filepath"
	"testing"
)

// TestRebuild_DoesNotRemoveStagingSymlink_Unix 锁定 staging 清理的「仅普通文件」守卫：
// `.sproxy-staging/` 下名字形状匹配、但实际是**符号链接**的条目不得被删除（os.Remove 会
// 删掉链接本身、放行池外内容的引用语义；而 os.Lstat 的 IsRegular 判定必须拦住）。
//
// 为什么不能靠目录覆盖：filepath.WalkDir 本身会跳过目录，IsRegular 守卫真正拦截的是
// 符号链接与设备文件这类「名字像中间文件、实质不是」的项，Windows 建链接需特权，故只在
// 非 Windows 平台运行。
func TestRebuild_DoesNotRemoveStagingSymlink_Unix(t *testing.T) {
	t.Parallel()
	env := newRebuildEnv(t, "v")
	link := ".sproxy-staging/o/user/a.sproxy-staging.0123456789abcdef.tmp"
	full := filepath.Join(env.root, filepath.FromSlash(link))
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatalf("WriteFile(outside): %v", err)
	}
	if err := os.Symlink(outside, full); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	if err := env.pool.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	if !exists(t, full) {
		t.Fatal("a symlink shaped like a staging temp must not be removed")
	}
	if b, rerr := os.ReadFile(outside); rerr != nil || string(b) != "outside" {
		t.Fatalf("link target must be untouched: b=%q err=%v", b, rerr)
	}
}
