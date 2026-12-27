// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"

	"github.com/cocomhub/sproxy/pkg/leader"
)

const (
	// envProcessLockFD 是优雅重启时父进程传给子进程的锁 fd 环境变量。
	envProcessLockFD = "SPROXY_PROCESS_LOCK_FD"
	// processLockRelDir/File 位于 storage_root 的 `.__` 内部目录（ListOwners 跳过，不污染租户命名空间）。
	processLockRelDir   = ".__locks"
	processLockFileName = "server.lock"
)

var activeProcessLock atomic.Pointer[leader.FileLock]

func setActiveProcessLock(l *leader.FileLock) {
	if l == nil {
		activeProcessLock.Store(nil)
		return
	}
	activeProcessLock.Store(l)
}

func serverProcessLockPath(storageRoot string) string {
	return filepath.Join(storageRoot, processLockRelDir, processLockFileName)
}

// acquireServerProcessLock 获取存储根的进程排他锁：优先接管优雅重启继承的锁 fd，
// 否则非阻塞创建锁；服务已运行时返回含 ErrBusy 的明确错误。
func acquireServerProcessLock(storageRoot string) (*leader.FileLock, error) {
	if storageRoot == "" {
		return nil, errors.New("storage_root 为空，无法获取进程锁")
	}
	path := serverProcessLockPath(storageRoot)
	if raw := os.Getenv(envProcessLockFD); raw != "" {
		_ = os.Unsetenv(envProcessLockFD) // 不向后续子进程泄漏继承锁 fd 约定
		fd, err := strconv.Atoi(raw)
		if err != nil || fd <= 0 {
			return nil, fmt.Errorf("继承锁 fd 非法（%s=%q）", envProcessLockFD, raw)
		}
		lock, aerr := leader.AdoptFileLock(fd, path)
		if aerr != nil {
			return nil, fmt.Errorf("接管继承的进程锁失败: %w", aerr)
		}
		return lock, nil
	}
	lock, err := leader.AcquireFileLockNonBlocking(path)
	if err != nil {
		if errors.Is(err, leader.ErrFileLockBusy) {
			return nil, fmt.Errorf("存储根 %q 正被另一个 sproxy 实例占用（锁文件 %s）: %w", storageRoot, path, err)
		}
		return nil, err
	}
	return lock, nil
}
