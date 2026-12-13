// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package baidupcs

// adapter_ops_test.go 补 `binaryAdapter` 的三个**服务端文件操作**（此前 0 覆盖）：
// `Move` / `Copy` / `Delete`。
//
// 三个方法的契约完全相同（三段）：
//  1. 二进制子命令成功 ⇒ 直接返回 nil（**不得**再调库兜底）；
//  2. 二进制失败 + 有兜底 ⇒ 用库兜底；兜底成功即成功；
//  3. 二进制失败 + **无**兜底 ⇒ 明确 `ErrUnsupported`（fail-closed，不静默成功）。
//
// 为什么必须钉：第 1 条若写成「无脑先兜底」，会在二进制可用时也走慢路径（实测库路径
// 风险见 AdapterConfig 注释）；第 3 条若静默返回 nil，用户以为删/移成功而数据仍在。
//
// 注入方式：`binaryAdapter.run` 是**构造期私有缝**（AGENTS 7b：不得替换包级变量）。

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// fakeFallback 记录兜底调用（库兜底的最小子集）。
type fakeFallback struct {
	calls  []string
	err    error
	onMove func(from, to string) error
}

func (f *fakeFallback) Upload(context.Context, string, string, bool) error { return nil }
func (f *fakeFallback) Download(context.Context, string, string) error     { return nil }
func (f *fakeFallback) Move(_ context.Context, from, to string) error {
	f.calls = append(f.calls, "Move:"+from+"->"+to)
	if f.onMove != nil {
		return f.onMove(from, to)
	}
	return f.err
}
func (f *fakeFallback) Copy(_ context.Context, from, to string) error {
	f.calls = append(f.calls, "Copy:"+from+"->"+to)
	return f.err
}
func (f *fakeFallback) Delete(_ context.Context, p string) error {
	f.calls = append(f.calls, "Delete:"+p)
	return f.err
}

// newOpsAdapter 构造带注入 runner 的 adapter。
func newOpsAdapter(ok bool, runErr error, fb libraryFallback) *binaryAdapter {
	a := newBinaryAdapter(AdapterConfig{Fallback: fb})
	a.run = func(context.Context, ...string) (bool, error) {
		if ok {
			return true, nil
		}
		if runErr == nil {
			runErr = errors.New("binary failed")
		}
		return false, runErr
	}
	return a
}

// TestBinaryAdapter_Move_Branches 锁定 Move 的三段契约。
func TestBinaryAdapter_Move_Branches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// ① 二进制成功 ⇒ 不调兜底。
	fb := &fakeFallback{}
	if err := newOpsAdapter(true, nil, fb).Move(ctx, "/a", "/b"); err != nil {
		t.Fatalf("二进制成功应返回 nil: %v", err)
	}
	if len(fb.calls) != 0 {
		t.Fatalf("二进制成功时不得调兜底，got %v", fb.calls)
	}

	// ② 二进制失败 + 兜底成功 ⇒ 成功。
	fb2 := &fakeFallback{}
	if err := newOpsAdapter(false, nil, fb2).Move(ctx, "/a", "/b"); err != nil {
		t.Fatalf("兜底成功应返回 nil: %v", err)
	}
	if len(fb2.calls) != 1 || fb2.calls[0] != "Move:/a->/b" {
		t.Fatalf("应恰好调用一次兜底 Move，got %v", fb2.calls)
	}

	// ③ 二进制失败 + **无**兜底 ⇒ ErrUnsupported（fail-closed）。
	if err := newOpsAdapter(false, nil, nil).Move(ctx, "/a", "/b"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("无兜底应 ErrUnsupported，got %v", err)
	}

	// ④ 二进制与兜底都失败 ⇒ 错误必须同时提及两者（排障需要）。
	bothErr := newOpsAdapter(false, nil, &fakeFallback{err: errors.New("lib boom")}).Move(ctx, "/a", "/b")
	if bothErr == nil || !strings.Contains(bothErr.Error(), "库兜底也失败") {
		t.Fatalf("双失败应给出组合错误，got %v", bothErr)
	}
}

// TestBinaryAdapter_Copy_Branches 锁定 Copy 的三段契约（与 Move 同形，独立断言防漂移）。
func TestBinaryAdapter_Copy_Branches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	fb := &fakeFallback{}
	if err := newOpsAdapter(true, nil, fb).Copy(ctx, "/a", "/b"); err != nil {
		t.Fatalf("二进制成功应返回 nil: %v", err)
	}
	if len(fb.calls) != 0 {
		t.Fatalf("二进制成功时不得调兜底，got %v", fb.calls)
	}

	fb2 := &fakeFallback{}
	if err := newOpsAdapter(false, nil, fb2).Copy(ctx, "/a", "/b"); err != nil {
		t.Fatalf("兜底成功应返回 nil: %v", err)
	}
	if len(fb2.calls) != 1 || fb2.calls[0] != "Copy:/a->/b" {
		t.Fatalf("应恰好调用一次兜底 Copy，got %v", fb2.calls)
	}

	if err := newOpsAdapter(false, nil, nil).Copy(ctx, "/a", "/b"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("无兜底应 ErrUnsupported，got %v", err)
	}
	if err := newOpsAdapter(false, nil, &fakeFallback{err: errors.New("lib boom")}).Copy(ctx, "/a", "/b"); err == nil ||
		!strings.Contains(err.Error(), "库兜底也失败") {
		t.Fatalf("双失败应给出组合错误，got %v", err)
	}
}

// TestBinaryAdapter_Delete_Branches 锁定 Delete 的三段契约。
//
// 注意：Delete 的兜底判据是**可选能力** `deleter`（`Adapter` 主接口不含 Delete）。
func TestBinaryAdapter_Delete_Branches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	fb := &fakeFallback{}
	if err := newOpsAdapter(true, nil, fb).Delete(ctx, "/a"); err != nil {
		t.Fatalf("二进制成功应返回 nil: %v", err)
	}
	if len(fb.calls) != 0 {
		t.Fatalf("二进制成功时不得调兜底，got %v", fb.calls)
	}

	fb2 := &fakeFallback{}
	if err := newOpsAdapter(false, nil, fb2).Delete(ctx, "/a"); err != nil {
		t.Fatalf("兜底成功应返回 nil: %v", err)
	}
	if len(fb2.calls) != 1 || fb2.calls[0] != "Delete:/a" {
		t.Fatalf("应恰好调用一次兜底 Delete，got %v", fb2.calls)
	}

	if err := newOpsAdapter(false, nil, nil).Delete(ctx, "/a"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("无兜底应 ErrUnsupported，got %v", err)
	}
	if err := newOpsAdapter(false, nil, &fakeFallback{err: errors.New("lib boom")}).Delete(ctx, "/a"); err == nil ||
		!strings.Contains(err.Error(), "库兜底也失败") {
		t.Fatalf("双失败应给出组合错误，got %v", err)
	}
}
