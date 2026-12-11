// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package api

// DuUsage 是 `du` 形态的目录用量（`GET /api/stats/du` 的 `data`）。
//
// 服务端（`pkg/server/ops`）遍历产出、SDK（`pkg/client`）解析 —— 单一定义在此。
type DuUsage struct {
	Path  string `json:"path"`
	Dirs  int    `json:"dirs"`
	Files int    `json:"files"`
	Size  int64  `json:"size"`
}
