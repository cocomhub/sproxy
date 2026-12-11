// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

// 本文件是缓存池**管理面的线上契约**（`/api/cache/*` 的请求/响应体）。
//
// 归属决策（2026-12-09，契约归属优先级 = 能力包优先）：这些结构描述的是**缓存能力本身**
// 的管理视图，服务端（`pkg/server/volumecache`）产出、CLI（`cmd/sclient cache ...`）
// 解析；此前两侧各定义一份（字段/json tag 完全相同且无守卫），现收敛到能力包，
// 两侧只保留别名。

// CacheEntryView 是缓存条目在管理面上的视图（含**窗口条目**的区间信息）。
//
// `Window` / `PartOff` / `PartEnd` 必须暴露（2026-12-02 生产实测）：同一密文 blob 会产生
// 多个 4 MiB 窗口条目，只给 `window_part=true` 时 CLI/UI 里几条看起来**完全一样**，
// 无法判断是否重复占用。
type CacheEntryView struct {
	Volume      string `json:"volume"`
	Path        string `json:"path"`
	Owner       string `json:"owner"`
	Size        int64  `json:"size"`
	State       string `json:"state"`
	Storage     int    `json:"storage"`
	AccessAt    int64  `json:"access_at"`
	RemoteMTime int64  `json:"remote_mtime,omitempty"`
	LocalHash   string `json:"local_hash,omitempty"`
	WindowPart  bool   `json:"window_part,omitempty"`
	Window      *int   `json:"window,omitempty"`
	PartOff     *int64 `json:"part_off,omitempty"`
	PartEnd     *int64 `json:"part_end,omitempty"`
}

// CachePoolCreateResponse 是创建缓存池的响应（`overlay_file` 仅在落盘失败回落时出现）。
type CachePoolCreateResponse struct {
	Success bool   `json:"success"`
	Name    string `json:"name"`
	Overlay string `json:"overlay_file,omitempty"`
	Message string `json:"message,omitempty"`
}

// CachePurgeResponse 是清理缓存的响应（`Pending` = 已摘除但物理残留的条目数）。
type CachePurgeResponse struct {
	Success bool   `json:"success"`
	Removed int    `json:"removed"`
	Bytes   int64  `json:"bytes"`
	Pending int    `json:"pending"`
	Warning string `json:"warning,omitempty"`
	Message string `json:"message,omitempty"`
}
