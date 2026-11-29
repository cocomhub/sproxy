// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package cache

// root_open_walk_linux_test.go 钉住 **逐段 openat 回落实现**（CI 的 Linux job 走 openat2、
// Windows 走 Lstat+Open，因此这条 macOS/BSD/老内核 Linux 的唯一实现此前零覆盖）。
// 直接驱动 `openNoFollowWalk` / `openNoFollowAtWith`，覆盖多段路径、中间段/末段符号链接、
// `..` 段与 ENOSYS 回落。

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// walkTestRoot 建一个含多段目录与文件的盘根，返回根 fd。
func walkTestRoot(t *testing.T) (string, int) {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "o", "user"), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "o", "user", "a.bin"), []byte("payload"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	f, err := os.Open(root)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return root, int(f.Fd())
}

// readAllFd 读 fd 的全部内容并关闭。
func readAllFd(t *testing.T, fd int) string {
	t.Helper()
	f := os.NewFile(uintptr(fd), "walk-fd")
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(f)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	return string(b)
}

// TestOpenNoFollowWalk_MultiSegment 多段普通路径正常打开。
func TestOpenNoFollowWalk_MultiSegment(t *testing.T) {
	t.Parallel()
	_, rootFd := walkTestRoot(t)
	fd, err := openNoFollowWalk(rootFd, "o/user/a.bin")
	if err != nil {
		t.Fatalf("openNoFollowWalk: %v", err)
	}
	if got := readAllFd(t, fd); got != "payload" {
		t.Fatalf("内容 = %q", got)
	}
}

// TestOpenNoFollowWalk_RejectsIntermediateSymlink 中间段是符号链接（指向根内）必须被拒。
func TestOpenNoFollowWalk_RejectsIntermediateSymlink(t *testing.T) {
	t.Parallel()
	root, rootFd := walkTestRoot(t)
	linkDir := filepath.Join(root, "o", "linkdir")
	if err := os.Symlink(filepath.Join(root, "o", "user"), linkDir); err != nil {
		t.Fatalf("symlink dir: %v", err)
	}
	if fd, err := openNoFollowWalk(rootFd, "o/linkdir/a.bin"); err == nil {
		_ = unix.Close(fd)
		t.Fatal("中间段符号链接必须被拒绝")
	}
}

// TestOpenNoFollowWalk_RejectsTerminalSymlink 末段是根内相对链接必须被拒（不重解析）。
func TestOpenNoFollowWalk_RejectsTerminalSymlink(t *testing.T) {
	t.Parallel()
	root, rootFd := walkTestRoot(t)
	link := filepath.Join(root, "o", "user", "link.bin")
	if err := os.Symlink("a.bin", link); err != nil {
		t.Fatalf("symlink file: %v", err)
	}
	if fd, err := openNoFollowWalk(rootFd, "o/user/link.bin"); err == nil {
		_ = unix.Close(fd)
		t.Fatal("末段符号链接（含根内相对目标）必须被拒绝")
	}
}

// TestOpenNoFollowWalk_RejectsDotDot 含 `..` 的路径必须被拒绝（不越根）。
func TestOpenNoFollowWalk_RejectsDotDot(t *testing.T) {
	t.Parallel()
	_, rootFd := walkTestRoot(t)
	if fd, err := openNoFollowWalk(rootFd, "o/../o/user/a.bin"); err == nil {
		_ = unix.Close(fd)
		t.Fatal("含 .. 的路径必须被拒绝")
	}
}

// TestOpenNoFollowAt_FallsBackOnENOSYS openat2 不可用（ENOSYS）时必须回落到逐段 openat。
func TestOpenNoFollowAt_FallsBackOnENOSYS(t *testing.T) {
	t.Parallel()
	_, rootFd := walkTestRoot(t)
	stub := func(int, string, *unix.OpenHow) (int, error) { return -1, unix.ENOSYS }
	fd, err := openNoFollowAtWith(rootFd, "o/user/a.bin", stub)
	if err != nil {
		t.Fatalf("ENOSYS 应回落逐段 openat：%v", err)
	}
	if got := readAllFd(t, fd); got != "payload" {
		t.Fatalf("内容 = %q", got)
	}
}

// TestOpenNoFollowWalk_RejectsRootRelativeLinkViaFallback 回落路径同样拒绝根内相对链接
// （语义不因「走了 fallback 分支」而放宽）。
func TestOpenNoFollowWalk_RejectsRootRelativeLinkViaFallback(t *testing.T) {
	t.Parallel()
	root, rootFd := walkTestRoot(t)
	if err := os.Symlink("a.bin", filepath.Join(root, "o", "user", "rel.bin")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if fd, err := openNoFollowWalk(rootFd, "o/user/rel.bin"); err == nil {
		_ = unix.Close(fd)
		t.Fatal("回落实现必须同样拒绝根内相对链接")
	}
}

// TestOpenNoFollowAt_PropagatesRealError 非 ENOSYS 错误原样返回（不静默回落）。
func TestOpenNoFollowAt_PropagatesRealError(t *testing.T) {
	t.Parallel()
	_, rootFd := walkTestRoot(t)
	stub := func(int, string, *unix.OpenHow) (int, error) { return -1, unix.EACCES }
	if _, err := openNoFollowAtWith(rootFd, "o/user/a.bin", stub); !errors.Is(err, unix.EACCES) {
		t.Fatalf("应原样返回 EACCES：%v", err)
	}
}
