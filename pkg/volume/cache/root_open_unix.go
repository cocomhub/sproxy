// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build unix

package cache

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// openNoFollow 用**一次 openat** 打开条目文件，拒绝路径上任一符号链接（P2-2 安全根治）。
//
// 为什么不能用 `os.Root.OpenFile(O_NOFOLLOW)`：`os.Root` 会把末段 `ELOOP` 交给
// `checkSymlink` ⇒ 沿**根内**目标重新解析并跟随（只拒绝越根链接）。这里直接对盘根 fd
// 做 `openat`/`openat2`，不在用户态重解析：
//   - Linux：`openat2` + `RESOLVE_BENEATH|RESOLVE_NO_MAGICLINKS|RESOLVE_NO_SYMLINKS`
//     ⇒ 任一符号链接（含中间段）都返回 ELOOP，且不越根；内核过老（ENOSYS）回落逐段 openat。
//   - 其他 Unix：逐段 `openat(O_NOFOLLOW|O_DIRECTORY)` + 末段 `openat(O_NOFOLLOW)`，
//     任一链接即 ELOOP。
//
// 两者都不存在「Lstat 检查后再 Open」的 TOCTOU 窗口：判定与打开是同一次系统调用。
func (r *cacheRoot) openNoFollowPlatform(rel string) (*os.File, error) {
	fd, err := openNoFollowAt(int(r.dir.Fd()), rel)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) ||
			errors.Is(err, unix.EXDEV) {
			// 缺失/链接/非普通布局：一律按未命中处理（调用方回源），不升级为业务错误。
			return nil, err
		}
		return nil, fmt.Errorf("cache: 打开条目 %q: %w", rel, err)
	}
	return os.NewFile(uintptr(fd), r.abs(rel)), nil
}

// openNoFollowWalk 逐段 openat 打开 rootFd 下的 "/" 分隔相对路径（不支持 openat2 的 Unix）。
func openNoFollowWalk(rootFd int, rel string) (int, error) {
	segs := strings.Split(rel, "/")
	dirFd := rootFd
	closeDir := func() {
		if dirFd != rootFd {
			_ = unix.Close(dirFd)
		}
	}
	defer closeDir()
	for i, seg := range segs {
		if seg == "" || seg == "." || seg == ".." {
			return -1, fmt.Errorf("cache: 非法条目相对路径段 %q（%q）: %w", seg, rel, fs.ErrInvalid)
		}
		last := i == len(segs)-1
		flags := unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW
		if !last {
			flags |= unix.O_DIRECTORY
		}
		fd, err := unix.Openat(dirFd, seg, flags, 0)
		if err != nil {
			return -1, err
		}
		if last {
			return fd, nil
		}
		if dirFd != rootFd {
			_ = unix.Close(dirFd)
		}
		dirFd = fd
	}
	return -1, fmt.Errorf("cache: 空条目相对路径: %w", fs.ErrInvalid)
}
