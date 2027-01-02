// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package client

// dedup.go —— 重复文件发现报告的 SDK 侧（GET /api/dedup/report）。

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
)

// DedupReportOptions 是 GET /api/dedup/report 的查询选项。
type DedupReportOptions struct {
	// Mode 是 ledger（默认，台账快照）或 scan（全量扫描）。
	Mode string
	// Subdir 是 scan 模式下 user 桶内相对子目录。
	Subdir string
	// Owner 仅 admin 可指定（跨租户扫描）；空 = 请求者自身。
	Owner string
	// Volume 是目标卷名（缺省 = 默认卷根）。
	Volume string
	// MaxFiles 是 scan 文件数上限（0 = 服务端默认；负数由服务端拒绝）。
	MaxFiles int
}

// DedupRef 是重复组内单个文件引用。
type DedupRef struct {
	Volume  string `json:"volume"`
	Rel     string `json:"rel"`
	ModTime int64  `json:"mod_time"`
}

// DedupGroup 是同一内容摘要的重复文件组。
type DedupGroup struct {
	Checksum string     `json:"checksum"`
	Size     int64      `json:"size"`
	Refs     []DedupRef `json:"refs"`
}

// DedupScanError 是扫描单文件失败记录（不中断整体报告）。
type DedupScanError struct {
	Rel    string `json:"rel"`
	Reason string `json:"reason"`
}

// DedupReport 是重复文件发现报告（对齐服务端 dedupview.Response 的 JSON 字段）。
type DedupReport struct {
	Mode           string           `json:"mode"`
	Owner          string           `json:"owner"`
	Groups         []DedupGroup     `json:"groups"`
	ScannedFiles   int              `json:"scanned_files"`
	TotalBytes     int64            `json:"total_bytes"`
	DuplicateBytes int64            `json:"duplicate_bytes"`
	Truncated      bool             `json:"truncated,omitempty"`
	Errors         []DedupScanError `json:"errors,omitempty"`
}

// GetDedupReport 查询重复文件发现报告（GET /api/dedup/report）。
func (c *FileClient) GetDedupReport(ctx context.Context, opts DedupReportOptions) (*DedupReport, error) {
	q := url.Values{}
	if opts.Mode != "" {
		q.Set("mode", opts.Mode)
	}
	if opts.Subdir != "" {
		q.Set("subdir", opts.Subdir)
	}
	if opts.Owner != "" {
		q.Set("owner", opts.Owner)
	}
	if opts.Volume != "" {
		q.Set("volume", opts.Volume)
	}
	if opts.MaxFiles != 0 {
		q.Set("max_files", strconv.Itoa(opts.MaxFiles))
	}
	path := "/api/dedup/report"
	if encoded := q.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var out DedupReport
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, fmt.Errorf("获取重复文件报告: %w", err)
	}
	return &out, nil
}
