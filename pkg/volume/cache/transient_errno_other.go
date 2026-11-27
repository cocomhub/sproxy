// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package cache

import (
	"slices"
	"syscall"
)

// transientWriteErrnos 是 **Unix/类 Unix** 下「可重试的传输瞬时失败」errno 集合。
//
// 这里的常量是真实 errno（与 `net` 包返回的错误链同源），与 Windows 的伪 errno 不同
// （见 transient_errno_windows.go 的说明）。
var transientWriteErrnos = []syscall.Errno{
	syscall.ECONNRESET,   // 对端重置连接（上传收完被 RST）
	syscall.ECONNABORTED, // 本机软件中止连接
	syscall.ECONNREFUSED, // 目标拒绝连接
	syscall.ETIMEDOUT,    // 连接超时
	syscall.EPIPE,        // 写已关闭的管道/套接字
}

// isTransientErrno 报告 errno 是否属于可重试的传输瞬时失败（Unix 口径）。
func isTransientErrno(errno syscall.Errno) bool {
	return slices.Contains(transientWriteErrnos, errno)
}
