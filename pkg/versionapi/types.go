// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package versionapi 承载文件版本列表的**线上契约类型**（`GET /api/versions` 的条目）。
//
// 为什么单独成包（2026-12-09 收敛）：`VersionInfo` 原先在 SDK（`pkg/client/version.go`）
// 与服务端（`pkg/server/versioning/handlers.go`）各定义一份，字段/json tag 完全相同且
// **没有漂移守卫** —— 任一侧加字段都会静默分叉（SDK 解析成零值）。
//
// 两侧都不能直接 import 对方（SDK ↛ 服务端；`pkg/server/versioning` 是 Managed 包，
// ↛ `pkg/client`），故按「通用能力上移到公共层」放进这个**零依赖**契约包。
package versionapi

// VersionInfo 是文件的一个历史版本。
type VersionInfo struct {
	Filename  string `json:"filename"`
	VersionID int64  `json:"version_id"` // 毫秒时间戳×1000 + 随机后缀（见服务端 newVersionID）
	Size      int64  `json:"size"`
	Checksum  string `json:"checksum,omitempty"`
	CreatedAt string `json:"created_at"`
}
