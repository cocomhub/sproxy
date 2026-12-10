// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package eventsapi 承载文件事件流的**线上契约类型**（`GET /api/events` 的条目）。
//
// 为什么单独成包（2026-12-09 收敛）：同一形状原先在 SDK（`client.FileEvent`）与服务端
// 事件总线（`pkg/server/eventbus.FileEvent`）各定义一份，且**没有漂移守卫**。事件是
// **增量消费**契约：`Cursor` 语义一旦错位，客户端会漏事件或重复消费。
package eventsapi

// FileEvent 是一条文件变更事件（游标单调递增）。
type FileEvent struct {
	Cursor uint64 `json:"cursor"`
	Action string `json:"action"`
	Owner  string `json:"owner"`
	Rel    string `json:"rel"`
	Size   int64  `json:"size,omitempty"`
}
