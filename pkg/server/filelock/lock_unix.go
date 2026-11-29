// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

// lock_unix.go（Unix）提供跨进程文件锁：syscall.Flock 独占锁。
// Windows 无 Flock 等价（见 lock_windows.go），本文件仅在非 Windows 构建。

package filelock

import (
	"errors"
	"os"
	"syscall"
)

// CrossProcessLocking 报告当前平台是否提供真正的跨进程文件锁（Unix = true）。
const CrossProcessLocking = true

// Lock 对 f 加独占文件锁（阻塞直到获得）。
// 同一进程内对同一文件的 Flock 可重入（不互斥）——进程内互斥由
// 调用方自己的锁承担，本锁只解决跨进程互斥。
func Lock(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
}

// LockNonBlocking 对 f 加独占文件锁（**不阻塞**）：已被其它进程持有时返回 ErrBusy。
//
// 用途：可选资源的启动互斥（如缓存池的 cache 盘）。阻塞版会把「第二实例指向同一目录」
// 变成无限期挂起，而可选资源此时应**放弃使用**并继续启动。
func LockNonBlocking(f *os.File) error {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		return nil
	}
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
		return ErrBusy
	}
	return err
}

// Unlock 释放 f 上的独占文件锁。
func Unlock(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
}
