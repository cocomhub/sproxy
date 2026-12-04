// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

import (
	"errors"
	"io/fs"
	"os"
	"testing"
)

// TestCreateStagingWith_RetriesWhenDirPruned 钉住「staging 目录被并发清理 ⇒ 重建后重试」。
//
// 背景（2026-12-04 CI windows/race 偶发）：`TestPool_WriteHandleCommitFailures` 报
// `mkdirat .sproxy-staging\v\o\user: Access is denied.` —— 两个并发写者共用同一 staging
// 父目录时，「删除即自动清理空目录」（#1604）会删掉**另一个写者刚建、还没落文件**的目录。
// 这是产品层竞态：写者重建目录重试即可（有界 3 次），不该把错误抛给用户。
func TestCreateStagingWith_RetriesWhenDirPruned(t *testing.T) {
	t.Parallel()
	var mkdirCalls, openCalls int
	mk := func(string, os.FileMode) error {
		mkdirCalls++
		return nil
	}
	op := func(string, int, os.FileMode) (*os.File, error) {
		openCalls++
		if openCalls < 2 {
			// 第一次：目录刚被并发清理（Windows 报 EACCES，Unix 报 ENOENT）——两种都覆盖。
			return nil, fs.ErrNotExist
		}
		return os.CreateTemp(t.TempDir(), "staging")
	}
	_, f, err := createStagingWith(mk, op, "o/user/a.bin")
	if err != nil {
		t.Fatalf("目录被并发清理后应重试成功，got %v", err)
	}
	_ = f.Close()
	if mkdirCalls < 2 || openCalls != 2 {
		t.Fatalf("应「重建目录 + 重试一次」，got mkdir=%d open=%d", mkdirCalls, openCalls)
	}
}

// TestCreateStagingWith_BoundedRetries 钉住重试**有界**（持续失败时返回错误，不无限循环）。
func TestCreateStagingWith_BoundedRetries(t *testing.T) {
	t.Parallel()
	openCalls := 0
	mk := func(string, os.FileMode) error { return nil }
	op := func(string, int, os.FileMode) (*os.File, error) {
		openCalls++
		return nil, fs.ErrPermission // 真的没权限
	}
	_, _, err := createStagingWith(mk, op, "o/user/b.bin")
	if err == nil {
		t.Fatal("持续失败必须返回错误")
	}
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("错误应包装原始原因，got %v", err)
	}
	if openCalls != stagingCreateAttempts {
		t.Fatalf("重试次数应为 %d（有界），got %d", stagingCreateAttempts, openCalls)
	}
}

// TestCreateStagingWith_RetriesWhenMkdirDenied 覆盖 CI 抓到的**原始形态**：
// `创建中间目录: mkdirat .sproxy-staging\v\o\user: Access is denied.`
// （Windows 上目录刚被并发清理时，mkdir 自身就报 EACCES，而不是 OpenFile 报 ENOENT。）
func TestCreateStagingWith_RetriesWhenMkdirDenied(t *testing.T) {
	t.Parallel()
	mkdirCalls := 0
	mk := func(string, os.FileMode) error {
		mkdirCalls++
		if mkdirCalls == 1 {
			return fs.ErrPermission // 首次：目录被并发清理（Windows 报 EACCES）
		}
		return nil
	}
	op := func(string, int, os.FileMode) (*os.File, error) {
		return os.CreateTemp(t.TempDir(), "staging")
	}
	_, f, err := createStagingWith(mk, op, "o/user/c.bin")
	if err != nil {
		t.Fatalf("mkdir 首次 EACCES 后应重建重试成功，got %v", err)
	}
	_ = f.Close()
	if mkdirCalls != 2 {
		t.Fatalf("应重试一次（mkdir 调用 2 次），got %d", mkdirCalls)
	}
}
