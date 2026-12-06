// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"
)

type captureIssueReporter struct {
	n         int
	volume    string
	kind      string
	path      string
	detail    string
	retryable bool
}

func (c *captureIssueReporter) ReportStorageIssue(volume, kind, path, detail string, retryable bool) {
	c.n++
	c.volume, c.kind, c.path, c.detail, c.retryable = volume, kind, path, detail, retryable
}

// TestReportChunkMissingOnRead 锁定「读取时后端不存在」→ 登记 blob_chunk_missing 事项：
// 真机负载里同一 blob not found 会反复 500（10 分钟 114 次），必须变成可操作事项而不是只刷日志。
func TestReportChunkMissingOnRead(t *testing.T) {
	t.Parallel()
	rep := &captureIssueReporter{}
	s := &SecretdataFS{opts: Options{VolumeName: "baidu", IssueReporter: rep, Algorithm: testAlgo}}

	s.reportChunkMissingOnRead("jav/a.mp4", "container-ds", 8, fs.ErrNotExist)
	if rep.n != 1 {
		t.Fatalf("上报次数 = %d, want 1", rep.n)
	}
	if rep.volume != "baidu" || rep.kind != issueKindBlobChunkMissing || rep.path != "jav/a.mp4" {
		t.Fatalf("上报字段 = (%q,%q,%q)", rep.volume, rep.kind, rep.path)
	}
	if rep.retryable {
		t.Fatal("分块缺失不可自愈，应 retryable=false")
	}
	if !strings.Contains(rep.detail, "chunk=8") {
		t.Fatalf("detail 缺少 chunk 信息: %q", rep.detail)
	}

	// 包装后的 os.ErrNotExist 也要识别（baidupcs 用 %w 同时包装 ErrNotFound + os.ErrNotExist）。
	rep.n = 0
	s.reportChunkMissingOnRead("jav/b.mp4", "ds", 1, fmt.Errorf("baidupcs: %w", fs.ErrNotExist))
	if rep.n != 1 {
		t.Fatalf("wrapped not-exist 未上报")
	}

	// 瞬时错误（超时/限流）不得固化成人工事项。
	rep.n = 0
	s.reportChunkMissingOnRead("jav/c.mp4", "ds", 2, errors.New("timeout"))
	if rep.n != 0 {
		t.Fatalf("瞬时错误不应上报, got %d", rep.n)
	}

	// 未装配 reporter 时 nil-safe。
	(&SecretdataFS{}).reportChunkMissingOnRead("jav/d.mp4", "ds", 3, fs.ErrNotExist)
}
