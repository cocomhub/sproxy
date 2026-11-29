// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build windows || (!linux && !unix)

package cache

import (
	"fmt"
	"io/fs"
	"os"
)

// openNoFollow 打开条目文件并**拒绝末段符号链接**（Windows / js 等无 openat 平台）。
//
// 为什么不能依赖 `os.Root.OpenFile(..., O_NOFOLLOW)`：Go 的 `os.Root` 把末段 `ELOOP`
// 交给 `checkSymlink` ⇒ **沿根内目标重新解析并跟随**（只拒绝越根链接）。旧读路径
// `Pool.Lookup` 的 `Lstat` 是拒绝任何链接，故这里保持同口径：先 `Lstat` 判非链接，再打开。
//
// 信任边界（TOCTOU）：Lstat 与 Open 之间若文件被换成链接，打开会跟随到**根内**目标
// （`os.Root` 保证不越根）。该窗口由 `openCacheRoot` 的**启动期独占校验**兜底：缓存盘根
// 必须是服务账号独占（Unix 校验 mode 无 group/other 写；Windows 校验 DACL 未向
// World/Users/Authenticated Users 授予写），不可信写者无法进入该窗口。Linux/其他 Unix
// 不经过本函数（它们用 `openat2`/逐段 `openat(O_NOFOLLOW)`，不存在检查-打开窗口）。
// Windows junction/重解析点：`root.Lstat` 的 Mode 不含 ModeSymlink，但随后的 `f.Stat()`/
// `openPinnedEntry` 的 `IsRegular` 兜住——重解析点打开后不是普通文件，按未命中回源。
func (r *cacheRoot) openNoFollowPlatform(rel string) (*os.File, error) {
	info, err := r.h.Lstat(rel)
	if err != nil {
		return nil, err
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("cache: 条目 %q 是符号链接（读路径拒绝跟随）: %w", rel, fs.ErrInvalid)
	}
	return r.h.Open(rel)
}
