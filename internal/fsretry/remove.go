// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package fsretry 提供「删除被并发占用文件」的**有界重试**（唯一实现）。
//
// 背景（2026-12-09，windows CI 实测）：异步持久化（写 `*.tmp` → rename）与删除竞争时，
// Windows 上 `os.Remove`/`os.RemoveAll` 会返回 `ERROR_SHARING_VIOLATION`
// （"The process cannot access the file because it is being used by another process"）——
// 一次失败就放弃会留下残留目录/文件（会话清理失败、测试断言失败）。POSIX 上同名语义是
// ENOTEMPTY/EBUSY 的短暂窗口，同一重试策略同样有效。
//
// 设计：短退避（10ms→20ms→40ms，总上限 ~70ms）——这类竞争窗口只与本地 fsync/句柄关闭有关，
// 不是网络往返，长退避属浪费；超过预算仍失败则由调用方决定是否告警（绝不无限重试）。

package fsretry

import (
	"errors"
	"io/fs"
	"os"
	"strings"
	"time"
)

// Attempts 是默认尝试次数（1 次原始 + 2 次重试）。
const Attempts = 3

// baseDelay 是首次退避（后续翻倍）。
const baseDelay = 10 * time.Millisecond

// Remove 删除单个文件；被占用/权限短暂失败时有界重试。
//
// 语义与 `os.Remove` 一致：目标不存在返回 nil（幂等）。
func Remove(path string) error {
	return retry(func() error { return os.Remove(path) })
}

// RemoveAll 删除目录树；被占用/权限短暂失败时有界重试。
//
// 语义与 `os.RemoveAll` 一致：目标不存在返回 nil。
func RemoveAll(path string) error {
	return retry(func() error { return os.RemoveAll(path) })
}

// Retry 执行一次「删除类操作」，遇短暂失败（占用/权限窗口）重试。
//
// 供调用方以**自定义删除动作**（如 os.Remove 之外的清理函数）复用同一重试语义。
func Retry(fn func() error) error { return retry(fn) }

// retry 执行 fn，遇「短暂失败」重试（Attempts 次，指数退避）。
func retry(fn func() error) error {
	var err error
	for attempt := range Attempts {
		if attempt > 0 {
			time.Sleep(baseDelay << (attempt - 1))
		}
		if err = fn(); err == nil || errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if !transient(err) {
			return err // 非短暂失败（如权限拒绝且不是占用）⇒ 立即返回，不做无谓重试
		}
	}
	return err
}

// transient 报告该错误是否值得重试：Windows 的 sharing violation 表现为
// `fs.ErrPermission`（syscall.ERROR_SHARING_VIOLATION 被映射）；POSIX 的 EBUSY/ENOTEMPTY
// 会落到 `fs.ErrInvalid` 之外的普通错误，用 "directory not empty"/"device or resource busy" 文本兜底。
func transient(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, fs.ErrPermission) {
		return true
	}
	msg := err.Error()
	for _, s := range []string{
		"being used by another process", // Windows
		"directory not empty",           // POSIX ENOTEMPTY（并发删/建窗口）
		"device or resource busy",       // POSIX EBUSY
	} {
		if strings.Contains(strings.ToLower(msg), s) {
			return true
		}
	}
	return false
}
