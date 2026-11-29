// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package cache

import (
	"errors"

	"golang.org/x/sys/unix"
)

// openNoFollowAt 用 openat2 一次性打开（内核 < 5.6 回落逐段 openat）。
//
// `RESOLVE_BENEATH` 拒绝 `..`/绝对路径越出盘根；`RESOLVE_NO_SYMLINKS` 拒绝路径上**任一**
// 符号链接（含末段与根内相对链接），`RESOLVE_NO_MAGICLINKS` 拒绝 /proc 等魔法链接。
// 说明：`RESOLVE_NO_SYMLINKS` 比旧 `Lstat`（只拒末段）更严格——缓存布局本不该有链接，
// 中间段若被换成链接同样视为未命中回源，方向安全。
func openNoFollowAt(rootFd int, rel string) (int, error) {
	return openNoFollowAtWith(rootFd, rel, unix.Openat2)
}

// openNoFollowAtWith 是 openNoFollowAt 的可注入实现：openat2 返回 ENOSYS 时回落到逐段
// `openat(O_NOFOLLOW|O_DIRECTORY)`（老内核，无 openat2）。生产入口恒传入非 nil 的
// `unix.Openat2`（故不做 nil 判断，那是不可达分支）。
func openNoFollowAtWith(rootFd int, rel string, openat2 func(int, string, *unix.OpenHow) (int, error)) (int, error) {
	how := &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_MAGICLINKS | unix.RESOLVE_NO_SYMLINKS,
	}
	fd, err := openat2(rootFd, rel, how)
	if err == nil {
		return fd, nil
	}
	if !errors.Is(err, unix.ENOSYS) {
		return -1, err
	}
	return openNoFollowWalk(rootFd, rel)
}
