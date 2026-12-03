// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package cache

import (
	"errors"
	"slices"
	"syscall"
)

// unavailableWriteErrnos 是 **Unix/类 Unix** 下「本地缓存盘不可用」的 errno 集合：
// 空间耗尽、配额耗尽、只读文件系统、设备/介质错误。命中即把该盘标记不可用（选盘器跳过），
// 等容量探测恢复；这只影响「还能不能继续缓存」，绝不中断业务读写（fail-open）。
//
// 刻意**不收** EACCES/EPERM（可能是单文件权限问题，不代表整盘不可用）与 ENOENT
// （路径竞态，交给冲突探测/重建处理）。
var unavailableWriteErrnos = []syscall.Errno{
	syscall.ENOSPC, // 磁盘空间耗尽
	syscall.EDQUOT, // 用户配额耗尽
	syscall.EROFS,  // 只读文件系统
	syscall.EIO,    // 设备/介质 I/O 错误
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
// 非空不是错误：并发写入可能刚在同一目录下建了条目 —— 此时保留目录才是正确行为。
func isDirNotEmptyErr(err error) bool {
	return errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, syscall.EEXIST)
}
