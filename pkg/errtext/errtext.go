// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package errtext 提供「把 error 转成日志/响应文案」的唯一实现。
//
// 为什么需要：`err.Error()` 对 nil 会 panic，各处于是各写一份 nil 兜底
// （实测 4 份副本、**两种语义**：空串 / "unknown"）。两套语义混用会让日志出现
// 「空白的错误」或把「无错误」写成 "unknown"，故收敛为两个**显式命名**的函数。
//
// 放 `pkg/`（不是 `internal/`）：`pkg/volume/ext/baidupcs` 是独立 module，
// 只能经 `replace` 引用根 module 的 `pkg/`（`internal/` 不可跨 module 导入）。
package errtext

// String 返回 err 的文案（nil ⇒ 空串）。
//
// 用于「该字段可空」的场景（如日志字段 `error=""` 表示无错误）。
func String(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// StringOrUnknown 返回 err 的文案（nil ⇒ "unknown"）。
//
// 用于「该字段必须有内容」的场景（如把错误写进审计/响应体，空串会被读成「没填」）。
func StringOrUnknown(err error) string {
	if err == nil {
		return "unknown"
	}
	return err.Error()
}
