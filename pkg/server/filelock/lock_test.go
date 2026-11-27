// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package filelock

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/cocomhub/sproxy/pkg/testutil"
)

// TestLock_Unlock_Relock 验证同一文件的加锁 → 解锁 → 再加锁全链路成功
// （Unix flock 语义；Windows 上 Lock/Unlock 是空操作，同样恒成功）。
func TestLock_Unlock_Relock(t *testing.T) {
	t.Parallel()
	dir := testutil.MkdirTemp(t, "filelock-relock-")
	path := filepath.Join(dir, "count")
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatalf("打开计数文件: %v", err)
	}
	defer f.Close()

	if err := Lock(f); err != nil {
		t.Fatalf("首次加锁: %v", err)
	}
	if err := Unlock(f); err != nil {
		t.Fatalf("解锁: %v", err)
	}
	if err := Lock(f); err != nil {
		t.Fatalf("解锁后再次加锁: %v", err)
	}
	if err := Unlock(f); err != nil {
		t.Fatalf("再次解锁: %v", err)
	}
}

// TestLock_ClosedFileErrorPath 验证失败路径：Unix 上对已关闭文件加锁返回错误
// （fd 无效 ⇒ flock EBADF）；Windows 的降级实现是空操作，不触任何系统调用，
// 故恒返回 nil——平台差异在此显式断言，避免误以为 Windows 也具备跨进程互斥。
func TestLock_ClosedFileErrorPath(t *testing.T) {
	t.Parallel()
	dir := testutil.MkdirTemp(t, "filelock-closed-")
	path := filepath.Join(dir, "count")
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatalf("打开计数文件: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("关闭计数文件: %v", err)
	}

	lockErr := Lock(f)
	if runtime.GOOS == "windows" {
		if lockErr != nil {
			t.Fatalf("Windows 降级实现应为空操作返回 nil, got %v", lockErr)
		}
		return
	}
	if lockErr == nil {
		t.Fatal("Unix 上对已关闭文件加锁必须返回错误（fd 无效）")
	}
}

// TestLockNonBlocking_BusyOrNoop 非阻塞加锁：无跨进程锁的平台（Windows）恒成功；Unix 下第二把
// （不同 fd）命中已持有的文件 ⇒ 立即返回 ErrBusy（**不阻塞**——这正是缓存池启动互斥
// 需要的语义：被占用就禁用该池，绝不能把启动挂死）。
func TestLockNonBlocking_BusyOrNoop(t *testing.T) {
	t.Parallel()
	path := filepath.Join(testutil.MkdirTemp(t, "filelock-nb-"), "count")
	first, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatalf("打开计数文件: %v", err)
	}
	defer first.Close()
	if lerr := LockNonBlocking(first); lerr != nil {
		t.Fatalf("首次非阻塞加锁: %v", lerr)
	}
	defer func() { _ = Unlock(first) }()

	second, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatalf("打开第二个句柄: %v", err)
	}
	defer second.Close()
	lockErr := LockNonBlocking(second)
	if !CrossProcessLocking {
		if lockErr != nil {
			t.Fatalf("本平台无跨进程锁（空操作）应恒成功, got %v", lockErr)
		}
		return
	}
	if !errors.Is(lockErr, ErrBusy) {
		t.Fatalf("已持有锁时非阻塞加锁应返回 ErrBusy（不阻塞）, got %v", lockErr)
	}
	// 释放后可再次获取。
	if uerr := Unlock(first); uerr != nil {
		t.Fatalf("解锁: %v", uerr)
	}
	if lerr := LockNonBlocking(second); lerr != nil {
		t.Fatalf("解锁后非阻塞加锁应成功: %v", lerr)
	}
	_ = Unlock(second)
}
