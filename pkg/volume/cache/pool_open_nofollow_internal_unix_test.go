// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package cache

// pool_open_nofollow_internal_unix_test.go 钉住 P2-2：读路径从「Lookup 的 Lstat」改为
// 「直接 Open + fstat」后必须保留**拒绝末段符号链接**的语义。
//
// 两个用例刻意区分链接目标形态：`os.Root` 的 `O_NOFOLLOW` 只拦「越根链接」，对**根内
// 相对链接**会沿目标重新解析并跟随（实测）——因此「根内相对链接必须被拒绝」才是本语义的
// 判别用例；「根外绝对链接」只覆盖 os.Root 的越根围栏，不能替代它。

import (
	"os"
	"path/filepath"
	"testing"
)

// TestPool_OpenEntryRejectsRootRelativeSymlink_Unix 条目被换成**根内相对**链接后不得命中
// （这是唯一能区分「Lstat 拒链接」与「os.Root 跟随根内链接」的形态）。
func TestPool_OpenEntryRejectsRootRelativeSymlink_Unix(t *testing.T) {
	t.Parallel()
	p, _, _, _ := newInternalRebuildPool(t, "v")
	target := EntryRef{Owner: "o", Volume: "v", Path: "o/user/target"}
	writeInternalClean(t, p, target, "secret-bytes")
	link := EntryRef{Owner: "o", Volume: "v", Path: "o/user/link"}
	writeInternalClean(t, p, link, "placeholder")
	linkPath := filepath.Join(p.Root(0), filepath.FromSlash(link.LocalName()))
	if err := os.Remove(linkPath); err != nil {
		t.Fatalf("remove: %v", err)
	}
	// 相对、同目录、指向根内另一份缓存文件。
	if err := os.Symlink("target", linkPath); err != nil {
		t.Fatalf("symlink(relative): %v", err)
	}
	if rc, ok := p.OpenEntry(link); ok {
		_ = rc.Close()
		t.Fatal("读路径不得跟随根内相对符号链接（否则会读到另一份缓存文件的字节）")
	}
	if rc, ok := p.OpenEntry(target); !ok {
		t.Fatal("普通文件条目应仍可打开")
	} else {
		_ = rc.Close()
	}
}

// TestPool_OpenEntryRejectsEscapingSymlink_Unix 根外绝对链接仍被 os.Root 围栏拒绝
// （与上面互补：这条只证明不越根，不能替代「拒根内链接」）。
func TestPool_OpenEntryRejectsEscapingSymlink_Unix(t *testing.T) {
	t.Parallel()
	p, _, _, _ := newInternalRebuildPool(t, "v")
	link := EntryRef{Owner: "o", Volume: "v", Path: "o/user/escape"}
	writeInternalClean(t, p, link, "placeholder")
	linkPath := filepath.Join(p.Root(0), filepath.FromSlash(link.LocalName()))
	if err := os.Remove(linkPath); err != nil {
		t.Fatalf("remove: %v", err)
	}
	outside := filepath.Join(t.TempDir(), "outside.bin")
	if err := os.WriteFile(outside, []byte("outside-bytes"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	if err := os.Symlink(outside, linkPath); err != nil {
		t.Fatalf("symlink(absolute): %v", err)
	}
	if rc, ok := p.OpenEntry(link); ok {
		_ = rc.Close()
		t.Fatal("读路径不得经符号链接读到盘根外")
	}
}
