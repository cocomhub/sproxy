// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// list_retry_delay_test.go 钉住装配期重试的**等待序列与封顶**（2026-12-05）。
//
// 背景：原序列 n²×5s = 5/20/45/80/125（累计 ≈ 4.6 分钟/容器）在多波容器重试叠加时
// 把启动拖到 20–40 分钟；封顶 20s 后累计 ≈ 85 秒，尝试次数不变。

import (
	"testing"
	"time"
)

func TestListInnerRetryDelay_CappedSequence(t *testing.T) {
	t.Parallel()
	base := defaultListInnerRetryBase
	cap := defaultListInnerRetryCap
	want := []time.Duration{0, 5 * time.Second, 20 * time.Second, 20 * time.Second, 20 * time.Second, 20 * time.Second}
	for attempt, w := range want {
		if got := listInnerRetryDelay(attempt, base, cap); got != w {
			t.Fatalf("attempt=%d got %v want %v", attempt, got, w)
		}
	}
	// 无封顶（cap<=0）时退化为原 n² 序列（可配置性不受影响）。
	if got := listInnerRetryDelay(3, base, 0); got != 45*time.Second {
		t.Fatalf("cap=0 应退化为 n² 序列，got %v", got)
	}
	// 累计等待才是关键指标：必须显著小于原先的 275s。
	var total time.Duration
	for a := 1; a < defaultListInnerAttempts; a++ {
		total += listInnerRetryDelay(a, base, cap)
	}
	if total != 85*time.Second {
		t.Fatalf("累计等待应为 85s，实际 %v", total)
	}
}
