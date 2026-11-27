// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package cache

import (
	"slices"
	"syscall"
)

// transientWriteErrnos 是 **Windows** 下「可重试的传输瞬时失败」errno 集合。
//
// 为什么不能复用 syscall.ECONNRESET 等常量（实测 Go 1.27 / Windows 11）：
// `syscall.ECONNRESET`=536870935 是 Go 映射的**伪 errno**，而真实 RST 的 errno 是
// `WSAECONNRESET`=10054；`errors.Is(realErr, syscall.ECONNRESET)` 恒 false
// （loopback RST 实测确认）。Windows 并未导出全部 WSA*（如 WSAECONNREFUSED/WSAETIMEDOUT
// 在 syscall 包中缺失），这里直接写数值并注明来源（WinSock2.h）。
//
// 刻意**不收** ERROR_BROKEN_PIPE(109)/ERROR_NO_DATA(232)：它们既表示网络管道断开，也表示
// 本地文件句柄被关闭（与「请求取消」同源），按 fail-closed 不纳入瞬时集合（少认只损失一次
// 补传机会，多认会留下不可补传的幽灵条目）。
var transientWriteErrnos = []syscall.Errno{
	syscall.WSAECONNRESET,   // 10054 WSAECONNRESET：连接被对端重置（上传收完被 RST）
	syscall.WSAECONNABORTED, // 10053 WSAECONNABORTED：本机软件中止连接
	10060,                   // WSAETIMEDOUT：连接超时
	10061,                   // WSAECONNREFUSED：目标拒绝连接
	10057,                   // WSAENOTCONN：套接字未连接（对端已断开）
	10058,                   // WSAESHUTDOWN：套接字已被关闭（写端已 shut down）
}

// isTransientErrno 报告 errno 是否属于可重试的传输瞬时失败（Windows 口径）。
func isTransientErrno(errno syscall.Errno) bool {
	return slices.Contains(transientWriteErrnos, errno)
}
