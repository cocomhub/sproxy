// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// blob_cleanup_test.go 钉住「删除失败必须上报可重试事项，不得静默留孤儿」
// （2026-12-04 用户裁定：彻底杜绝孤儿）。

import (
	"context"
	"errors"
	"io/fs"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// fsErrNotExist 便于在测试里构造「对象不存在」。
func fsErrNotExist() error { return fs.ErrNotExist }

// failingDeleteFS 删除恒失败（模拟远端删除错误）。
type failingDeleteFS struct {
	syncpkg.FS
	err error
}

func (f failingDeleteFS) Delete(context.Context, string) error { return f.err }

// recordingIssueReporter 记录上报的事项。
type recordingIssueReporter struct {
	kind, path, detail string
	retryable          bool
	n                  int
}

func (r *recordingIssueReporter) ReportStorageIssue(_, kind, path, detail string, retryable bool) {
	r.kind, r.path, r.detail, r.retryable = kind, path, detail, retryable
	r.n++
}

// TestDeleteBlobOrReport_ReportsOnFailure 删除失败 ⇒ 上报 blob_cleanup_failed（可重试）。
func TestDeleteBlobOrReport_ReportsOnFailure(t *testing.T) {
	t.Parallel()
	rep := &recordingIssueReporter{}
	s := &SecretdataFS{inner: failingDeleteFS{err: errors.New("remote 5xx")},
		opts: Options{VolumeName: "v1", IssueReporter: rep, Algorithm: testAlgo}}

	s.deleteBlobOrReport(context.Background(), "ctr/blobname")

	if rep.n != 1 {
		t.Fatalf("删除失败必须上报 1 次, got %d", rep.n)
	}
	if rep.kind != issueKindBlobCleanupFailed {
		t.Fatalf("kind 应为 %q, got %q", issueKindBlobCleanupFailed, rep.kind)
	}
	if rep.path != "ctr/blobname" {
		t.Fatalf("上报路径应为被删 blob（执行器按它重试）, got %q", rep.path)
	}
	if !rep.retryable {
		t.Fatal("该事项可自动重试（删除是幂等的）")
	}
}

// TestDeleteBlobOrReport_NotExistIsSilent 目标本就不存在 ⇒ 不上报（幂等收敛，不制造噪声）。
func TestDeleteBlobOrReport_NotExistIsSilent(t *testing.T) {
	t.Parallel()
	rep := &recordingIssueReporter{}
	s := &SecretdataFS{inner: failingDeleteFS{err: fsErrNotExist()},
		opts: Options{VolumeName: "v1", IssueReporter: rep, Algorithm: testAlgo}}

	s.deleteBlobOrReport(context.Background(), "ctr/gone")

	if rep.n != 0 {
		t.Fatalf("对象不存在不应上报（否则每次重试都产生噪声）, got %d", rep.n)
	}
}

// TestDeleteBlobOrReport_SuccessIsSilent 删除成功 ⇒ 不上报。
func TestDeleteBlobOrReport_SuccessIsSilent(t *testing.T) {
	t.Parallel()
	rep := &recordingIssueReporter{}
	s := &SecretdataFS{inner: okDeleteFS{}, opts: Options{VolumeName: "v1", IssueReporter: rep, Algorithm: testAlgo}}

	s.deleteBlobOrReport(context.Background(), "ctr/ok")

	if rep.n != 0 {
		t.Fatalf("成功不应上报, got %d", rep.n)
	}
}

// okDeleteFS 删除恒成功。
type okDeleteFS struct{ syncpkg.FS }

func (okDeleteFS) Delete(context.Context, string) error { return nil }
