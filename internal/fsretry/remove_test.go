// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package fsretry

import (
	"os"
	"path/filepath"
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

// TestRemoveAll_DoesNotRetryPermanentFailure 永久失败（如目标不存在以外的权限拒绝）不得重试。
func TestRemoveAll_DoesNotRetryPermanentFailure(t *testing.T) {
	t.Parallel()
	calls := 0
	err := retry(func() error {
		calls++
		return &os.PathError{Op: "remove", Path: "x", Err: os.ErrInvalid}
	})
	if err == nil {
		t.Fatal("永久失败必须返回错误")
	}
	if calls != 1 {
		t.Fatalf("永久失败不得重试（实得 %d 次）", calls)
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
