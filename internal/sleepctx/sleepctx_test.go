// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sleepctx

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestWait(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// d<=0 且未取消 ⇒ true（等价「无需等待」）。
	if !Wait(ctx, 0) || !Wait(ctx, -time.Second) {
		t.Fatal("非正的等待时长应视为「立即可继续」")
	}
	// 正常计时到点 ⇒ true。
	if !Wait(ctx, time.Millisecond) {
		t.Fatal("未被取消时应睡满并返回 true")
	}
}

// TestWait_CancelledDoesNotSleepFull 是核心判据：取消必须**立即**返回 false，
// 不得睡满退避（否则退出被拖慢、甚至看起来像挂住）。
func TestWait_CancelledDoesNotSleepFull(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	if Wait(ctx, 30*time.Second) {
		t.Fatal("已取消的 ctx 必须返回 false")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("取消后不得睡满退避，实际耗时 %v", elapsed)
	}
	// d<=0 且已取消 ⇒ false（取消优先）。
	if Wait(ctx, 0) {
		t.Fatal("已取消时 d<=0 也必须返回 false")
	}
}

func TestWaitErr(t *testing.T) {
	t.Parallel()
	if err := WaitErr(context.Background(), time.Millisecond); err != nil {
		t.Fatalf("未取消应返回 nil, got %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := WaitErr(ctx, 30*time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("取消应返回 context.Canceled, got %v", err)
	}
}
