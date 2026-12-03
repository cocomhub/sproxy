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
