// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package leader

import (
	"os"
	"syscall"
	"testing"
)

// dupTestFD 复制 f 的底层描述符并返回**独立**的新 fd。
//
// 为什么必须复制：`AdoptFileLock` 会接管并（在错误路径/Release 时）Close 传入的 fd；
// 若把 `os.File` 自己的 fd 直接交出去，原 `*os.File` 的内层 finalizer 仍会在 GC 时
// 再关一次同一 fd（fd 号可能已被其它资源复用）⇒ 偶发把别的测试的句柄关掉。
func dupTestFD(t *testing.T, f *os.File) int {
	t.Helper()
	dup, err := syscall.Dup(int(f.Fd()))
	if err != nil {
		t.Fatalf("Dup fd: %v", err)
	}
	return dup
}

// closeTestFD 关闭由 dupTestFD 复制出来的 fd（当 AdoptFileLock 早退、未接手它时）。
func closeTestFD(fd int) { _ = syscall.Close(fd) }
