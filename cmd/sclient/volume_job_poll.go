// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// volume_job_poll.go：异步任务（meta-audit / orphans）轮询的**状态去重打印**唯一实现。
//
// 纪律：同一状态只打印一次（真机 2026-12-08：这两个命令都曾把同一行 `{"state":"running"}` 刷十几次）；
// 终态必须打印；非 JSON 体原样透传（解析失败绝不丢输出）。

import (
	"encoding/json"
	"net/http"
)

// jobStatePrinter 决定「这一轮轮询该不该打印」（**异步任务轮询的唯一实现**：meta-audit / orphans 共用）。
//
// 纪律：**同一状态只打印一次**（真机 2026-12-07：一次审计刷出十几行完全相同的
// `{"state":"running",...}`）；终态（done/failed）必须打印；非 JSON 体原样透传，
// 绝不因解析失败而丢输出。
type jobStatePrinter struct {
	last string
}

// Next 返回应输出的文本与是否输出。
func (p *jobStatePrinter) Next(body []byte, code int) (string, bool) {
	key := string(body)
	// 用 `state` + `started_at` 作为去重键：新任务（started_at 变）必须重新打印。
	var probe struct {
		State     string `json:"state"`
		StartedAt string `json:"started_at"`
	}
	if err := json.Unmarshal(body, &probe); err == nil && probe.State != "" {
		key = probe.State + "|" + probe.StartedAt
	}
	final := code == http.StatusOK || code >= http.StatusInternalServerError
	if key == p.last && !final {
		return "", false
	}
	if key == p.last && final {
		return "", false // 终态体相同（重复轮询命中同一结果）⇒ 也不重复打印
	}
	p.last = key
	return string(body), true
}
