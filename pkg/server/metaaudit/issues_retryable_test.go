// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package metaaudit

// issues_retryable_test.go 钉住「缺失分块事项的 retryable 随能力」（2026-12-06）：
// 只有装配层判定「该卷可自动修复（配了备份目录 + 后端支持 parity）」时才 retryable=true，
// 否则保持 needs_human（零回归）。

import (
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// recordingCenter 记录上报的 retryable（用真实 Center 会引入持久化，这里只看调用）。
type recordingCenter struct {
	retryable []bool
}

func (r *recordingCenter) ReportStorageIssue(volume, kind, path, detail string, retryable bool) {
	r.retryable = append(r.retryable, retryable)
}

func TestReportMissingChunkIssues_RetryableFollowsCapability(t *testing.T) {
	t.Parallel()
	rep := syncpkg.MetaAuditReport{MissingChunks: 2, MissingOwners: []string{"a/x.bin", "a/y.bin"}}

	// 未启用自动修复 ⇒ 全部 needs_human（retryable=false）。
	off := &recordingCenter{}
	s2 := &Service{d: Deps{ChunkRepairEnabled: func(string) bool { return false }}}
	s2.reportMissingChunkIssuesTo(off, "v", rep)
	for i, got := range off.retryable {
		if got {
			t.Fatalf("未启用自动修复时第 %d 条必须 retryable=false", i)
		}
	}

	on := &recordingCenter{}
	s3 := &Service{d: Deps{ChunkRepairEnabled: func(string) bool { return true }}}
	s3.reportMissingChunkIssuesTo(on, "v", rep)
	for i, got := range on.retryable {
		if !got {
			t.Fatalf("启用自动修复时第 %d 条必须 retryable=true", i)
		}
	}
}
