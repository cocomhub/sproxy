// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package api

import "time"

// DownloadStats 是云下载任务的**下载统计**（任务详情/完成响应里的 `download_stats`）。
//
// 服务端（`pkg/cloud`）产出、SDK（`pkg/client`）解析 —— 单一定义在此，两侧只保留别名。
type DownloadStats struct {
	StartedAt      time.Time `json:"started_at"`
	FinishedAt     time.Time `json:"finished_at"`
	DurationMs     int64     `json:"duration_ms,omitempty"`
	AnonymousBytes int64     `json:"anonymous_bytes,omitempty"` // 匿名（免账号）通道字节
	AccountBytes   int64     `json:"account_bytes,omitempty"`   // 账号通道字节
	BytesPerSecond int64     `json:"bytes_per_second,omitempty"`
	SourceCreated  time.Time `json:"source_created_at"` // 源文件创建时间（带外）
	SourceModified time.Time `json:"source_modified_at"`
}

// ProgressSample 是云下载进度流里的一条采样（任务详情 `progress_samples[]`）。
type ProgressSample struct {
	At         time.Time `json:"at"`
	Downloaded int64     `json:"downloaded"`
	Total      int64     `json:"total"`
	// RateBps 是**相邻两次采样之间的实测速率**（字节/秒；首点 0，不编造）。
	RateBps int64 `json:"rate_bps"`
	// Stage 是采样时所处阶段：resolving | downloading | verifying | transferring。
	Stage string `json:"stage,omitempty"`
}

// CloudArchiveResult 是「云端任务归档」接口的响应（批量归档时带 skipped 清单）。
type CloudArchiveResult struct {
	Success      bool     `json:"success"`
	Message      string   `json:"message,omitempty"`
	File         string   `json:"file,omitempty"`
	Size         int64    `json:"size,omitempty"`
	Checksum     string   `json:"checksum,omitempty"`
	TaskCount    int      `json:"task_count,omitempty"`
	SkippedCount int      `json:"skipped_count,omitempty"`
	SkippedTasks []string `json:"skipped_tasks,omitempty"`
}
