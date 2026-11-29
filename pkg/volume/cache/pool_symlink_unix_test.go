// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package cache_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// TestPool_LookupDoesNotFollowSymlink_Unix 在可创建符号链接的平台上锁定「Lookup 不跟随
// 符号链接」：缓存根内的条目路径被换成指向池外同内容文件的链接时不得命中（否则读路径
// 会越过缓存根，读到池外任意文件）。Windows 上建链接需特权，故本用例只在非 Windows 生效。
func TestPool_LookupDoesNotFollowSymlink_Unix(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/link"}
	writeEntry(t, p, ref, "payload")
	full := filepath.Join(p.Root(0), filepath.FromSlash(ref.LocalName()))
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("payload"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	if err := os.Remove(full); err != nil {
		t.Fatalf("remove cached file: %v", err)
	}
	if err := os.Symlink(outside, full); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if _, ok := p.Lookup(ref); ok {
		t.Fatal("Lookup must not follow a symlink out of the cache root")
	}
}

// TestPool_RootReplaceBySymlinkRejected 锁定「根句柄围栏」：启动后把缓存根整体换成指向池外
// 目录的符号链接，后续写/读仍必须落在**原始目录**（句柄固定），绝不能被重定向到链接目标。
//
// 这是安全审查义务的唯一可执行证据：旧实现用 filepath.Join(root, ...) 做每一步 IO，换链接
// 后 MkdirAll/OpenFile/Rename 会跟着链接写到池外；句柄化后同样的操作只相对原始目录。
func TestPool_RootReplaceBySymlinkRejected(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	root := p.Root(0)
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	writeEntry(t, p, ref, "payload")

	// 把根目录移走并换成指向池外目录的符号链接（模拟外部进程在启动校验后替换根）。
	moved := root + "-moved"
	if err := os.Rename(root, moved); err != nil {
		t.Fatalf("rename root: %v", err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, root); err != nil {
		t.Fatalf("symlink root: %v", err)
	}

	// 既有条目仍可经句柄读到（路径解析不会穿过链接落入池外）。
	if _, ok := p.Lookup(ref); !ok {
		t.Fatal("Lookup must keep resolving through the held root handle")
	}
	if b, err := os.ReadFile(filepath.Join(moved, filepath.FromSlash(ref.LocalName()))); err != nil || string(b) != "payload" {
		t.Fatalf("read through handle = %q, %v", b, err)
	}

	// 新写入必须落在被移走的原始目录，池外目录不得出现任何条目文件。
	ref2 := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/b"}
	writeEntry(t, p, ref2, "secret")
	b, err := os.ReadFile(filepath.Join(moved, filepath.FromSlash(ref2.LocalName())))
	if err != nil || string(b) != "secret" {
		t.Fatalf("new entry must land in the original directory: b=%q err=%v", b, err)
	}
	if entries, derr := os.ReadDir(outside); derr != nil || len(entries) != 0 {
		t.Fatalf("writes must not escape through the replaced root: entries=%v err=%v", entries, derr)
	}
}

// TestPool_RootReplacedAfterOpenStaysFenced_Unix 是同一围栏的「无符号链接」变体：把缓存根
// 整体移走、原路径放一个空目录冒充新根——读写必须仍落在被移走的原始目录，冒充目录保持为空。
// （Windows 上 os.Root 的目录句柄会直接让根目录 rename 失败，故只在该平台外验证。）
func TestPool_RootReplacedAfterOpenStaysFenced_Unix(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	root := p.Root(0)
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	writeEntry(t, p, ref, "payload")

	moved := root + "-moved"
	if err := os.Rename(root, moved); err != nil {
		t.Fatalf("rename root: %v", err)
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatalf("recreate decoy root: %v", err)
	}
	if _, ok := p.Lookup(ref); !ok {
		t.Fatal("Lookup must keep resolving through the held root handle")
	}
	ref2 := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/b"}
	writeEntry(t, p, ref2, "secret")
	if b, err := os.ReadFile(filepath.Join(moved, filepath.FromSlash(ref2.LocalName()))); err != nil || string(b) != "secret" {
		t.Fatalf("new entry must land in the original directory: b=%q err=%v", b, err)
	}
	if entries, derr := os.ReadDir(root); derr != nil || len(entries) != 0 {
		t.Fatalf("decoy root directory must stay untouched: entries=%v err=%v", entries, derr)
	}
}
