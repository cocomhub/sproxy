// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package cache

import (
	"errors"
	"slices"
	"syscall"
)

// unavailableWriteErrnos 是 **Windows** 下「本地缓存盘不可用」的 errno 集合。
//
// Windows 的 Go syscall 只导出了 ENOSPC(ERROR_DISK_FULL=112)/EROFS 的部分映射：
// `syscall.ENOSPC` 在 Windows 上映射到 ERROR_DISK_FULL，`syscall.EDQUOT`/`syscall.EIO`
// 常量不存在 —— 因此这里直接写 WinError 数值（来源：WinError.h）并保留 syscall.ENOSPC
// 作为跨平台可读项。ERROR_REQUEST_ABORTED/网络类错误**不收**：它们不代表整盘不可用。
var unavailableWriteErrnos = []syscall.Errno{
	syscall.ENOSPC, // 112 ERROR_DISK_FULL：磁盘空间耗尽（Go 在 Windows 上的映射）
	112,            // ERROR_DISK_FULL：显式同值（防映射变化）
	39,             // ERROR_HANDLE_DISK_FULL：磁盘已满（部分 samba/NAS 直返）
	19,             // ERROR_WRITE_PROTECT：只读介质
	1117,           // ERROR_IO_DEVICE：设备 I/O 错误
}

// isStorageUnavailableErr 报告本地写错误是否意味着整块缓存盘不可用（平台口径）。
func isStorageUnavailableErr(err error) bool {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return false
	}
	return slices.Contains(unavailableWriteErrnos, errno)
}

// isDirNotEmptyErr 报告错误是否表示「目录非空」（清理空父目录时用来静默停止向上）。
//
// Windows 上 `RemoveDirectory` 对非空目录返回 ERROR_DIR_NOT_EMPTY(145)；Go 的
// `syscall.ENOTEMPTY` 在 Windows 上是 536870930 之类的伪值，对真实错误恒 false ⇒ 这里直接
// 比对 WinError 数值（同时保留跨平台的 errors.Is，一旦 Go 映射变化也不会漏判）。
func isDirNotEmptyErr(err error) bool {
	if errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, syscall.EEXIST) {
		return true
	}
	const errDirNotEmpty = syscall.Errno(145) // ERROR_DIR_NOT_EMPTY
	return errors.Is(err, errDirNotEmpty)
}
