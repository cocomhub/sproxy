// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// read_failure_issue_test.go 锁定「读取解密失败必须登记事项，不能只写日志」（2026-12-04）。
//
// 真实数据（WSL 部署实例 3 天日志）：`打开文件失败 … 解密 blocklet 失败: message authentication
// failed` 共 138 次，其中「已失效该对象缓存，回源重试一次」后**仍然失败**——即**存储数据本身
// 不可解密**（确定性 MAC 失败，不是缓存瞬态）。此前这类失败**只有一行 ERROR 日志**：
//   - 用户在 `/api/issues` 看不到，也无从知道「哪个文件永久不可读」；
//   - 没有任何收敛路径（既不会重试，也不会转人工）。
// 这与 `KindBlobPendingVerify` 的既有纪律冲突（「绝不静默」）。

import (
	"context"
	"errors"
	"testing"
)

// TestWithCacheInvalidateRetry_ReportsDeterministicReadFailure
// 「失效缓存后重试仍失败」必须上报一条 `blob_read_failed`（retryable=false，rel 稳定用于去重）。
func TestWithCacheInvalidateRetry_ReportsDeterministicReadFailure(t *testing.T) {
	t.Parallel()
	rep := &recordingReporter{}
	s := &SecretdataFS{opts: Options{VolumeName: "vol1", IssueReporter: rep, Algorithm: testAlgo}}

	inv := invalidatorStub{}
	_, _, err := s.withCacheInvalidateRetry(t.Context(), "dir/a.bin", inv,
		func() ([]byte, error) {
			return nil, errors.New("shardseal: 解密失败: message authentication failed")
		},
		errors.New("解密失败（首次）"))
	if err == nil {
		t.Fatal("重试失败必须返回错误")
	}
	got := rep.snapshot()
	if len(got) != 1 {
		t.Fatalf("必须恰好上报 1 条事项（不得静默，也不得重复）：%+v", got)
	}
	if got[0].volume != "vol1" || got[0].kind != "blob_read_failed" || got[0].path != "dir/a.bin" {
		t.Fatalf("上报内容不符：%+v", got[0])
	}
	if got[0].retryable {
		t.Fatal("确定性数据损坏不可自动重试（重试必然复现同一 MAC 失败）⇒ retryable 必须 false")
	}
}

// TestWithCacheInvalidateRetry_NoReportWhenRetrySucceeds 自愈成功（缓存损坏）**不得**上报事项。
func TestWithCacheInvalidateRetry_NoReportWhenRetrySucceeds(t *testing.T) {
	t.Parallel()
	rep := &recordingReporter{}
	s := &SecretdataFS{opts: Options{VolumeName: "vol1", IssueReporter: rep, Algorithm: testAlgo}}

	_, _, err := s.withCacheInvalidateRetry(t.Context(), "dir/b.bin", invalidatorStub{},
		func() ([]byte, error) { return []byte("ok"), nil }, errors.New("首次失败"))
	if err != nil {
		t.Fatalf("重试成功不应返回错误：%v", err)
	}
	if got := rep.snapshot(); len(got) != 0 {
		t.Fatalf("缓存损坏自愈成功不得上报（否则会把自愈当故障）：%v", got)
	}
}

// TestWithCacheInvalidateRetry_NoReportWhenInvalidateFails 失效本身失败 ⇒ 结论未知，不上报。
func TestWithCacheInvalidateRetry_NoReportWhenInvalidateFails(t *testing.T) {
	t.Parallel()
	rep := &recordingReporter{}
	s := &SecretdataFS{opts: Options{VolumeName: "vol1", IssueReporter: rep, Algorithm: testAlgo}}
	inv := invalidatorStub{err: errors.New("cache down")}

	_, _, err := s.withCacheInvalidateRetry(t.Context(), "dir/c.bin", inv,
		func() ([]byte, error) { return nil, errors.New("解密失败") }, errors.New("首次失败"))
	if err == nil {
		t.Fatal("应返回原错误")
	}
	if got := rep.snapshot(); len(got) != 0 {
		t.Fatalf("失效失败时结论未知（可能是缓存问题），不得上报为数据损坏：%v", got)
	}
}

// invalidatorStub 是 syncpkg.CacheInvalidator 的最小替身。
type invalidatorStub struct{ err error }

func (s invalidatorStub) InvalidateCachedObject(_ context.Context, _ string) error { return s.err }
