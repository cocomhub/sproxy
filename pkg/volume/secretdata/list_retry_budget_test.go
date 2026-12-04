// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// list_retry_budget_test.go 钉住「装配期列举的有界重试」语义（2026-12-04 真机）。
//
// 现象（一天内 2 次服务起不来）：
//   `secretdata: 列容器 "<path>" 失败（拒绝不完整视图挂载）: 获取目录下的文件列表`
// 旧预算 = 3 次（等待 5s+20s ≈ 25s）在外部网盘长抖动窗口下不够 ⇒ boot fail-closed。
// 新预算 = 6 次（5/20/45/80/125s ≈ 4.6 分钟），**成功路径零额外延迟**，耗尽仍 fail-closed。

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"sync/atomic"
	"testing"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// flakyListFS 让 ListDir 前 n 次失败（io.EOF），之后委托真实 LocalFS。
type flakyListFS struct {
	*syncpkg.LocalFS
	failTimes int32
	calls     int32
}

func (f *flakyListFS) ListDir(ctx context.Context, dir string) ([]syncpkg.Entry, error) {
	n := atomic.AddInt32(&f.calls, 1)
	if n <= f.failTimes {
		return nil, io.EOF // 外部网盘瞬时截断（真机同形）
	}
	return f.LocalFS.ListDir(ctx, dir)
}

// TestListInner_RetriesTransientThenSucceeds 瞬时失败 ⇒ 重试后成功（不 fail-closed）。
func TestListInner_RetriesTransientThenSucceeds(t *testing.T) {
	t.Parallel()
	base := syncpkg.NewLocalFS(t.TempDir(), nil)
	if err := base.MakeDir(context.Background(), "ctr"); err != nil {
		t.Fatalf("MakeDir: %v", err)
	}
	inner := &flakyListFS{LocalFS: base, failTimes: 2}
	s := &SecretdataFS{inner: inner, opts: Options{Algorithm: testAlgo, listRetryBase: time.Millisecond}}

	if _, err := s.listInner(context.Background(), "ctr"); err != nil {
		t.Fatalf("瞬时失败应由重试吸收：%v", err)
	}
	if got := atomic.LoadInt32(&inner.calls); got != 3 {
		t.Fatalf("应在第 3 次尝试成功（calls=%d）", got)
	}
}

// TestListInner_FailsClosedAfterBudget 持续失败 ⇒ 用尽预算后仍失败（安全语义不变）。
func TestListInner_FailsClosedAfterBudget(t *testing.T) {
	t.Parallel()
	base := syncpkg.NewLocalFS(t.TempDir(), nil)
	inner := &flakyListFS{LocalFS: base, failTimes: 1 << 30}
	s := &SecretdataFS{inner: inner, opts: Options{Algorithm: testAlgo, listRetryBase: time.Millisecond}}

	if _, err := s.listInner(context.Background(), "ctr"); err == nil {
		t.Fatal("持续失败必须 fail-closed（绝不挂载不完整视图）")
	}
	// 预算**不得被改小**（真机 25s 窗口不够 ⇒ 服务起不来）。
	if defaultListInnerAttempts < 6 {
		t.Fatalf("装配期列举预算不得低于 6 次（真机一天 2 次 boot fail 的依据）：%d", defaultListInnerAttempts)
	}
	if got := atomic.LoadInt32(&inner.calls); got != defaultListInnerAttempts {
		t.Fatalf("预算应为 %d 次，实际 %d（预算被改小会让真机抖动再次击穿启动）", defaultListInnerAttempts, got)
	}
}

// TestListInner_NotExistNotRetried 不存在是确定性结论 ⇒ 不重试（省时、不掩盖）。
func TestListInner_NotExistNotRetried(t *testing.T) {
	t.Parallel()
	base := syncpkg.NewLocalFS(t.TempDir(), nil)
	inner := &notExistFS{LocalFS: base}
	s := &SecretdataFS{inner: inner, opts: Options{Algorithm: testAlgo, listRetryBase: time.Millisecond}}

	_, err := s.listInner(context.Background(), "missing")
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("应原样返回不存在错误（含 fs.ErrNotExist 链）：%v", err)
	}
	if got := atomic.LoadInt32(&inner.calls); got != 1 {
		t.Fatalf("不存在不得重试（calls=%d）", got)
	}
}

var errNotFoundForTest = fmt.Errorf("列目录: %w", fs.ErrNotExist)

// notExistFS 恒返回「不存在」类错误。
type notExistFS struct {
	*syncpkg.LocalFS
	calls int32
}

func (f *notExistFS) ListDir(context.Context, string) ([]syncpkg.Entry, error) {
	atomic.AddInt32(&f.calls, 1)
	return nil, errNotFoundForTest
}
