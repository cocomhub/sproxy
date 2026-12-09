// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package atomicfile

// atomicfile_test.go 钉住原子落盘的四条不变量（2026-12-05 收敛为唯一实现）：
//  1. 成功 ⇒ 目标内容正确、**没有 .tmp 残留**、权限按 perm 生效；
//  2. 写内容失败 ⇒ 目标**保持原样**（旧内容不被截断）、临时文件被清理；
//  3. rename 瞬时失败 ⇒ 有界重试后成功（Windows sharing violation 的确定性模拟）；
//  4. rename 持续失败 ⇒ 返回错误（**不静默吞掉**），目标仍是旧内容。

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// 小包装让用例短一点（不引入第三方断言库）。
type ioWriter = io.Writer

func timeNow() time.Time                  { return time.Now() }
func timeSince(t time.Time) time.Duration { return time.Since(t) }

func tmpLeftovers(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	var out []string
	for _, e := range ents {
		if strings.Contains(e.Name(), ".tmp") {
			out = append(out, e.Name())
		}
	}
	return out
}

func TestWriteFile_Success(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "a.json")
	if err := WriteFile(path, []byte("new"), 0o640); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "new" {
		t.Fatalf("内容 = %q err=%v, want \"new\"", got, err)
	}
	if left := tmpLeftovers(t, dir); len(left) != 0 {
		t.Fatalf("成功后不得残留临时文件: %v", left)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	// Windows 上 Chmod 只能切换只读位（PERM 恒 0666），权限断言只在 POSIX 有意义。
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o640 {
		t.Fatalf("权限 = %o, want 640", info.Mode().Perm())
	}
}

// TestWriteFile_DefaultsPerm 锁 perm==0 ⇒ DefaultPerm（不因省略参数而放宽权限）。
func TestWriteFile_DefaultsPerm(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "b.json")
	if err := WriteFile(path, []byte("x"), 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != DefaultPerm {
		t.Fatalf("权限 = %o, want %o", info.Mode().Perm(), DefaultPerm)
	}
}

// TestWrite_WriteErrorKeepsTarget 锁「写失败不得破坏已有内容」：这是 tmp→rename 的核心价值。
func TestWrite_WriteErrorKeepsTarget(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "c.json")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	boom := errors.New("boom")
	err := Write(path, 0o600, func(w ioWriter) error {
		if _, werr := w.Write([]byte("new")); werr != nil {
			return werr
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("错误应包含写入失败原因, got %v", err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != "old" {
		t.Fatalf("失败时必须保留旧内容, got %q", got)
	}
	if left := tmpLeftovers(t, dir); len(left) != 0 {
		t.Fatalf("失败路径必须清理临时文件: %v", left)
	}
}

func TestRenameWithRetry_TransientThenSuccess(t *testing.T) {
	t.Parallel()
	calls := 0
	rename := func(tmp, dst string) error {
		calls++
		if calls < 3 {
			return errors.New("sharing violation")
		}
		return nil
	}
	if err := RenameWithRetry(rename, "a.tmp", "a"); err != nil {
		t.Fatalf("前两次失败后应成功: %v", err)
	}
	if calls != 3 {
		t.Fatalf("调用次数 = %d, want 3", calls)
	}
}

func TestRenameWithRetry_ExhaustedReturnsError(t *testing.T) {
	t.Parallel()
	calls := 0
	rename := func(tmp, dst string) error {
		calls++
		return errors.New("still held")
	}
	err := RenameWithRetry(rename, "a.tmp", "a")
	if err == nil {
		t.Fatal("重试耗尽必须返回错误（不得静默吞掉）")
	}
	if !strings.Contains(err.Error(), "5 次尝试后") {
		t.Fatalf("错误应说明尝试次数: %v", err)
	}
	if calls != 5 {
		t.Fatalf("调用次数 = %d, want 5", calls)
	}
}

// TestRenameWithRetry_FirstTryNoWait 正常路径零额外延迟（首试成功即返回）。
func TestRenameWithRetry_FirstTryNoWait(t *testing.T) {
	t.Parallel()
	start := timeNow()
	if err := RenameWithRetry(func(tmp, dst string) error { return nil }, "a.tmp", "a"); err != nil {
		t.Fatalf("首次成功应返回 nil: %v", err)
	}
	if d := timeSince(start); d > renameBackoff {
		t.Fatalf("首次成功不得等待退避（耗时 %v）", d)
	}
}

// TestWrite_RenameExhaustedKeepsTarget 是**最重要的不变量**：原子写失败时目标必须保持原样。
//
// 这条用例同时钉住一个历史缺陷模式：某些实现为了绕过 Windows「rename 不能覆盖已存在文件」
// 会先 `os.Remove(目标)` 再 rename —— 一旦 rename 仍失败，目标就永久消失（新旧两不存）。
func TestWrite_RenameExhaustedKeepsTarget(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "d.json")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	renameErr := errors.New("access is denied")
	err := writeWith(path, 0o600, func(w io.Writer) error {
		_, werr := w.Write([]byte("new"))
		return werr
	}, func(tmp, dst string) error { return renameErr })
	if !errors.Is(err, renameErr) {
		t.Fatalf("应上抛 rename 失败, got %v", err)
	}
	got, rerr := os.ReadFile(path)
	if rerr != nil || string(got) != "old" {
		t.Fatalf("目标必须保持旧内容（不得先删后 rename）: %q err=%v", got, rerr)
	}
	if left := tmpLeftovers(t, dir); len(left) != 0 {
		t.Fatalf("失败路径必须清理临时文件: %v", left)
	}
}

// TestWriteWithCommit_CommitErrorKeepsTarget 钉住 commit 回调失败时目标保持原样、临时文件清理。
func TestWriteWithCommit_CommitErrorKeepsTarget(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "e.json")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	boom := errors.New("commit rejected")
	err := WriteWithCommit(path, 0o600, func(w ioWriter) error {
		_, werr := w.Write([]byte("new"))
		return werr
	}, func(string) error { return boom })
	if !errors.Is(err, boom) {
		t.Fatalf("应上抛 commit 失败, got %v", err)
	}
	got, rerr := os.ReadFile(path)
	if rerr != nil || string(got) != "old" {
		t.Fatalf("commit 失败必须保留旧内容: %q err=%v", got, rerr)
	}
	if left := tmpLeftovers(t, dir); len(left) != 0 {
		t.Fatalf("失败路径必须清理临时文件: %v", left)
	}
}
