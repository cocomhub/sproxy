// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cloud

import "errors"

// ErrTaskNotFound 表示「任务不存在 / 不可见（跨 owner）」。
//
// 为什么需要哨兵（2026-12-03）：状态码此前靠**文案子串匹配**决定
// （`strings.Contains(err.Error(), "task not found")` ⇒ 404），一旦改文案
// （如本地化）就静默退化成 400。哨兵 + `errors.Is` 让「文案」与「判定」解耦。
var ErrTaskNotFound = errors.New("任务不存在")

// ErrGroupNotFound 表示「任务组不存在 / 不可见（跨 owner）」。理由同 ErrTaskNotFound。
var ErrGroupNotFound = errors.New("任务组不存在")

// 以下哨兵用于**状态码/行为判定**（勿用文案匹配；改文案不得改变语义）。
//
// 背景（2026-12-03）：`pkg/server/cloudtasks/groupErrorStatus` 曾用
// `strings.Contains(err.Error(), "语义空洞")` 之类决定 400/409 —— 文案一改（本地化/润色）
// 就静默退化成 500。「判据」与「文案」必须解耦。
var (
	// ErrFilenameConflict 组内文件名冲突（客户端输入错误 → 409）。
	ErrFilenameConflict = errors.New("filename conflicts detected")
	// ErrDuplicateURL 同一 URL 重复提交（客户端输入错误 → 409）。
	ErrDuplicateURL = errors.New("duplicate URL")
	// ErrNoOutput 任务无任何产出（save=false + 本地不下载 + 无转存）→ 400。
	ErrNoOutput = errors.New("no productive output")
	// ErrVolumeNotAssembled 转存目标卷未装配 → 400（配置问题，非服务端故障）。
	ErrVolumeNotAssembled = errors.New("target volume not assembled")
	// ErrVolumeProtocolUndeclared 目标卷未声明可解析协议 → 400。
	ErrVolumeProtocolUndeclared = errors.New("target volume protocol undeclared")
	// ErrSecretsVolumeTarget 把 secrets 密钥卷当转存目标 → 400。
	ErrSecretsVolumeTarget = errors.New("secrets key volume cannot be a transfer target")
	// ErrCannotCancel 任务处于不可取消状态 → 400。
	ErrCannotCancel = errors.New("cannot cancel task in current status")
)
