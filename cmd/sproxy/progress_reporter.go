// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"io"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/databackup"
)

// progressReporter 对库层逐条进度回调做节流（约 1s 一条），输出到 stderr/独立 writer，
// 不污染 --json 的标准输出。首次事件立即输出，便于短任务也能看到进度行。
type progressReporter struct {
	w        io.Writer
	interval time.Duration
	last     time.Time
}

func newProgressReporter(w io.Writer) *progressReporter {
	if w == nil {
		w = io.Discard
	}
	return &progressReporter{w: w, interval: time.Second}
}

func (r *progressReporter) report(p databackup.Progress) {
	if r == nil || r.w == nil {
		return
	}
	now := time.Now()
	if !r.last.IsZero() && now.Sub(r.last) < r.interval {
		return
	}
	r.last = now
	fmt.Fprintf(r.w, "进度：entries=%d files=%d dirs=%d symlinks=%d hardlinks=%d total_bytes=%d current=%s/%s\n",
		p.Entries, p.Files, p.Dirs, p.Symlinks, p.Hardlinks, p.TotalBytes, p.Root, p.Path)
}
