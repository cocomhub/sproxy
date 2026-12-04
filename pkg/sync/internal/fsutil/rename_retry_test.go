// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package fsutil

import (
	"errors"
	"testing"
)

// TestRenameWithRetry_SucceedsAfterTransientFailures 钉住「瞬时 sharing violation 可自愈」：
// 前 N 次失败、第 N+1 次成功 ⇒ 整体成功（Windows 上 os.Rename 覆盖被占用目标即此形态）。
func TestRenameWithRetry_SucceedsAfterTransientFailures(t *testing.T) {
	t.Parallel()
	calls := 0
	rename := func(string, string) error {
		calls++
		if calls < 3 {
			return errors.New("Access is denied")
		}
		return nil
	}
	if err := RenameWithRetry(rename, "a.tmp", "a"); err != nil {
		t.Fatalf("瞬时失败应在重试后成功，got %v", err)
	}
	if calls != 3 {
		t.Fatalf("应在第 3 次成功，实际调用 %d 次", calls)
	}
}

// TestRenameWithRetry_ExhaustedReturnsError 钉住「重试耗尽仍返回错误」——绝不把真实落盘失败
// 静默变成成功。
func TestRenameWithRetry_ExhaustedReturnsError(t *testing.T) {
	t.Parallel()
	calls := 0
	boom := errors.New("permission denied")
	rename := func(string, string) error {
		calls++
		return boom
	}
	err := RenameWithRetry(rename, "a.tmp", "a")
	if !errors.Is(err, boom) {
		t.Fatalf("耗尽后必须包装并返回最后一次错误，got %v", err)
	}
	if calls != renameRetryAttempts {
		t.Fatalf("应恰好尝试 %d 次，实际 %d 次", renameRetryAttempts, calls)
	}
}

// TestRenameWithRetry_FirstTryNoExtraCall 正常路径零额外开销（只调一次）。
func TestRenameWithRetry_FirstTryNoExtraCall(t *testing.T) {
	t.Parallel()
	calls := 0
	rename := func(string, string) error { calls++; return nil }
	if err := RenameWithRetry(rename, "a.tmp", "a"); err != nil {
		t.Fatalf("不应失败: %v", err)
	}
	if calls != 1 {
		t.Fatalf("成功路径应只调用 1 次，实际 %d 次", calls)
	}
}
