// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// reverifyFake 是被装饰链包住的「支持重校验」的卷 FS（模拟 secretdata）。
type reverifyFake struct {
	syncpkg.FS
	called []string
	err    error
}

func (f *reverifyFake) ReverifyEntry(_ context.Context, rel string) error {
	f.called = append(f.called, rel)
	return f.err
}

// wrapperFake 是**透明装饰器**（实现 Inner()，本身不实现 ReverifyEntry）。
type wrapperFake struct {
	syncpkg.FS
	inner syncpkg.FS
}

func (w *wrapperFake) Inner() syncpkg.FS { return w.inner }

// TestReverifyPendingBlob_ThroughDecorators 锁定（2026-12-01 实测缺口）：
// `reverifyPendingBlob` 曾直接对 `VolumeView()` 结果做类型断言
// ⇒ 视图被 `trusted.Guard/Wrap`、`capacity`、`cache` 等**装饰器**包住时断言失败
// ⇒ 291 条 `blob_pending_verify` 全部报「卷不支持重校验能力（需人工处理）」、
// attempts 涨到 4 却永远无法收敛（实测 last_error 分布 100% 是该错误）。
//
// 正确行为：沿 `Inner()` **逐层下探**到真正实现该能力的卷（`syncpkg.Innermost`）。
func TestReverifyPendingBlob_ThroughDecorators(t *testing.T) {
	t.Parallel()
	leaf := &reverifyFake{}
	wrapped := &wrapperFake{inner: &wrapperFake{inner: leaf}}
	err := reverifyInto(wrapped, context.Background(), "rel/a.bin")
	if err != nil {
		t.Fatalf("应穿透装饰器找到能力并成功: %v", err)
	}
	if len(leaf.called) != 1 || leaf.called[0] != "rel/a.bin" {
		t.Fatalf("应调用最内层的 ReverifyEntry，实际 %+v", leaf.called)
	}
}

// TestReverifyPendingBlob_MissingCapabilityErrors 锁定 fail-closed：
// 下探后仍无该能力 ⇒ **返回错误**（事项退避/转人工，绝不静默成功）。
func TestReverifyPendingBlob_MissingCapabilityErrors(t *testing.T) {
	t.Parallel()
	err := reverifyInto(&wrapperFake{inner: &reverifyFakeNoCap{}}, context.Background(), "x")
	if err == nil {
		t.Fatal("无能力时必须返回错误（不得静默成功）")
	}
}

// TestReverifyPendingBlob_PropagatesError 锁定：下层错误必须传播（供 recordFailure 记录 last_error）。
func TestReverifyPendingBlob_PropagatesError(t *testing.T) {
	t.Parallel()
	want := errors.New("下层不可见")
	leaf := &reverifyFake{err: want}
	if err := reverifyInto(&wrapperFake{inner: leaf}, context.Background(), "y"); !errors.Is(err, want) {
		t.Fatalf("下层错误应原样上抛，实际 %v", err)
	}
}

// reverifyFakeNoCap 是**没有** ReverifyEntry 能力的卷。
type reverifyFakeNoCap struct{ syncpkg.FS }
