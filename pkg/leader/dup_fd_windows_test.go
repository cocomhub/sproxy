// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package leader

import (
	"os"
	"testing"

	"golang.org/x/sys/windows"
)

// dupTestFD 复制 f 的底层句柄并返回**独立**的新句柄值。
//
// 为什么必须复制：`AdoptFileLock` 会接管并（在错误路径/Release 时）Close 传入的 fd；
// 若把 `os.File` 自己的句柄直接交出去，原 `*os.File` 的内层 finalizer 仍会在 GC 时
// 再关一次同一句柄（句柄值可能已被其它资源复用）⇒ 偶发破坏并行用例的文件锁
// （2026-12-31 实测：`TestLocalLeaderElector_SecondAcquireFails` 等 7/12 偶发失败）。
func dupTestFD(t *testing.T, f *os.File) int {
	t.Helper()
	cur := windows.CurrentProcess()
	var dup windows.Handle
	if err := windows.DuplicateHandle(cur, windows.Handle(f.Fd()), cur, &dup,
		0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
		t.Fatalf("DuplicateHandle: %v", err)
	}
	return int(dup)
}

// closeTestFD 关闭由 dupTestFD 复制出来的句柄（当 AdoptFileLock 早退、未接手它时）。
func closeTestFD(fd int) { _ = windows.CloseHandle(windows.Handle(fd)) }
