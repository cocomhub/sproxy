// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package audit

import (
	"testing"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

func TestUploadTraceFromMeta_StructAndMap(t *testing.T) {
	t.Parallel()
	snap := syncpkg.UploadTraceSnapshot{Version: 1, Mode: "simple", MD5: syncpkg.UploadMD5Summary{Status: "converged", TotalFiles: 1, ConvergedFiles: 1, FirstPassConverged: true}}
	if got, ok := UploadTraceFromMeta(map[string]any{"upload_trace": snap}); !ok || got.Mode != "simple" {
		t.Fatalf("struct 解析失败: ok=%v got=%+v", ok, got)
	}
	if got, ok := UploadTraceFromMeta(map[string]any{"upload_trace": map[string]any{"version": float64(1), "mode": "chunked"}}); !ok || got.Mode != "chunked" {
		t.Fatalf("map 解析失败: ok=%v got=%+v", ok, got)
	}
	if _, ok := UploadTraceFromMeta(nil); ok {
		t.Fatal("nil meta 不应命中")
	}
	if _, ok := UploadTraceFromMeta(map[string]any{"upload_trace": "bad"}); ok {
		t.Fatal("非法类型不应命中")
	}
}

func TestSummarizeUploads_DedupeLatestAndCounts(t *testing.T) {
	t.Parallel()
	mk := func(obj string, md5 syncpkg.UploadMD5Summary) AuditEvent {
		tr := syncpkg.NewUploadTrace("simple", time.Unix(1, 0))
		tr.SetMD5(md5)
		return AuditEvent{Action: "upload", Owner: "o", Volume: "v", Object: obj, Result: "success",
			Meta: map[string]any{"upload_trace": tr.Snapshot(time.Unix(2, 0))}}
	}
	// 同一文件先 pending 后 converged：去重取最新（converged + first_pass_count 不计前者）。
	events := []AuditEvent{
		mk("a.bin", syncpkg.UploadMD5Summary{Status: "pending", TotalFiles: 1, ConvergedFiles: 0, FirstPassConverged: false, TotalBlobs: 2, ConvergedBlobs: 0, PendingBlobs: 2}),
		mk("b.bin", syncpkg.UploadMD5Summary{Status: "converged", TotalFiles: 1, ConvergedFiles: 1, FirstPassConverged: true, TotalBlobs: 1, ConvergedBlobs: 1}),
		mk("a.bin", syncpkg.UploadMD5Summary{Status: "converged", TotalFiles: 1, ConvergedFiles: 1, FirstPassConverged: false, TotalBlobs: 2, ConvergedBlobs: 2}),
		{Action: "delete", Owner: "o", Volume: "v", Object: "x", Result: "success"},
		{Action: "upload", Owner: "o", Volume: "v", Object: "legacy.bin", Result: "success"},
	}
	sum := SummarizeUploads(events)
	if sum.TotalFiles != 2 || sum.ConvergedFiles != 2 || sum.FirstPassConvergedFiles != 1 || sum.PendingFiles != 0 || sum.UntrackedFiles != 1 {
		t.Fatalf("去重/计数不符: %+v", sum)
	}
	if sum.TotalBlobs != 3 || sum.ConvergedBlobs != 3 || sum.PendingBlobs != 0 {
		t.Fatalf("blob 汇总不符: %+v", sum)
	}
}
