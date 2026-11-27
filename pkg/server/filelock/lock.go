// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// lock.go 承载跨平台共享的锁语义（哨兵错误）；平台相关实现在 lock_unix.go /
// lock_windows.go。

package filelock

import "errors"

// ErrBusy 表示非阻塞加锁时该文件已被其它进程持有（`EWOULDBLOCK` 的可移植映射）。
//
// 调用方据此**禁用**依赖该锁的资源（如缓存池）而不是阻塞等待：跨进程共享同一可重建
// 资源时，等待只会把启动挂死，而放弃使用的代价为零。
var ErrBusy = errors.New("filelock: 锁已被其它进程持有")
