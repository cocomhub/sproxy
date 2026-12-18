// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// md5SummaryVerifyFS 模拟批量校验结果（可控每个 blob 的 MD5 权威性）。
type md5SummaryVerifyFS struct {
	syncpkg.FS
	converged bool
}

func (f *md5SummaryVerifyFS) VerifyMany(_ context.Context, items []syncpkg.VerifyItem) []syncpkg.VerifyResult {
	out := make([]syncpkg.VerifyResult, len(items))
	for i, it := range items {
		out[i] = syncpkg.VerifyResult{Item: it, State: syncpkg.VerifyOK, MD5Converged: f.converged}
	}
	return out
}

func TestWriteFile_UploadTraceMD5Summary(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		converged bool
		want      string
		wantFiles int
		firstPass bool
	}{
		{name: "first-pass-converged", converged: true, want: "converged", wantFiles: 1, firstPass: true},
		{name: "pending", converged: false, want: "pending", wantFiles: 0, firstPass: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inner := &md5SummaryVerifyFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil), converged: tc.converged}
			sfs, err := NewFS(inner, Options{
				Secret: []byte("test-secret-key-000"), Algorithm: testAlgo, TempDir: t.TempDir(),
				Block: shardseal.BlockPolicy{Mode: "random", Min: 32 << 10, Max: 32 << 10},
			})
			if err != nil {
				t.Fatalf("NewFS: %v", err)
			}
			start := time.Now()
			trace := syncpkg.NewUploadTrace("chunked", start)
			ctx := syncpkg.WithUploadTrace(context.Background(), trace)
			data := bytes.Repeat([]byte("md5-summary-"), 10*1024) // 120 KiB ⇒ 多块
			if werr := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, "d/f.bin", bytes.NewReader(data), int64(len(data)), 0); werr != nil {
				t.Fatalf("WriteFile: %v", werr)
			}
			snap := trace.Snapshot(time.Now())
			if snap.MD5.Status != tc.want || snap.MD5.ConvergedFiles != tc.wantFiles || snap.MD5.FirstPassConverged != tc.firstPass {
				t.Fatalf("MD5 汇总不符: %+v", snap.MD5)
			}
			if snap.MD5.TotalFiles != 1 || snap.MD5.TotalBlobs == 0 {
				t.Fatalf("必须体现总文件数/总 blob 数: %+v", snap.MD5)
			}
			if tc.converged && snap.MD5.ConvergedBlobs != snap.MD5.TotalBlobs {
				t.Fatalf("首次全收敛应计入 converged_blobs: %+v", snap.MD5)
			}
			if !tc.converged && snap.MD5.PendingBlobs == 0 {
				t.Fatalf("未收敛应计入 pending_blobs: %+v", snap.MD5)
			}
			foundVerify := false
			for _, p := range snap.Phases {
				if p.Name == string(syncpkg.PhaseVerify) {
					foundVerify = true
				}
			}
			if !foundVerify {
				t.Fatalf("应记录 verify 阶段: %+v", snap.Phases)
			}
		})
	}
}
