// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package fsretry

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestRemoveAll_RetriesTransientFailure 锁定「短暂失败重试」：前两次返回可重试错误，
// 第三次成功 ⇒ 必须返回 nil（模拟 Windows sharing violation 的短窗口）。
func TestRemoveAll_RetriesTransientFailure(t *testing.T) {
	t.Parallel()
	calls := 0
	err := retry(func() error {
		calls++
		if calls < 3 {
			return &os.PathError{Op: "remove", Path: "x", Err: os.ErrPermission}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("重试后应成功，实得: %v", err)
	}
	if calls != 3 {
		t.Fatalf("应尝试 3 次，实得 %d", calls)
	}
}

// TestRetry_PlatformErrnoStillRetried 锁定「不按平台 errno 分类」：
// 既有 cloud 用例注入 Windows 共享违规原值（errno 32），linux 上 32=EPIPE —— 任何按平台
// 识别的判据都会漏 ⇒ 必须对「非 ErrNotExist」一律重试，且预算耗尽后返回最后一次错误。
func TestRetry_PlatformErrnoStillRetried(t *testing.T) {
	t.Parallel()
	calls := 0
	err := retry(func() error {
		calls++
		return &os.PathError{Op: "remove", Path: "x", Err: syscall.Errno(32)}
	})
	if err == nil {
		t.Fatal("预算耗尽必须返回错误（不伪装成功）")
	}
	if calls != Attempts {
		t.Fatalf("应尝试 %d 次，实得 %d", Attempts, calls)
	}
}

// TestRemoveAll_IdempotentWhenMissing 目标不存在 ⇒ nil（与 os.RemoveAll 语义一致）。
func TestRemoveAll_IdempotentWhenMissing(t *testing.T) {
	t.Parallel()
	if err := RemoveAll(filepath.Join(t.TempDir(), "never")); err != nil {
		t.Fatalf("删除不存在的路径应返回 nil: %v", err)
	}
}

// TestRemove_DeletesFile 正常路径。
func TestRemove_DeletesFile(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "f.txt")
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatalf("准备文件: %v", err)
	}
	if err := Remove(p); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("文件应已删除，stat err=%v", err)
	}
}

// TestRetry_BoundedByTime 重试总耗时有界（不退化为长等待）。
func TestRetry_BoundedByTime(t *testing.T) {
	t.Parallel()
	start := time.Now()
	_ = retry(func() error { return &os.PathError{Op: "remove", Path: "x", Err: os.ErrPermission} })
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("重试预算过长：%v（应 ~70ms 级）", elapsed)
	}
}
