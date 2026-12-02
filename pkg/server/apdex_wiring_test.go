// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// apdex_wiring_test.go 锁定 `apdex_threshold` 的**启动装配**（2026-12，设计 §3）。
//
// 缺陷：文档承诺「启动装配（SetApdexThreshold）」，但该函数**只有测试调用**
// ⇒ 配置改成 200ms 也恒按默认 500ms 分档，`sproxy_apdex` 与三个分档计数全部失真。
//
// 判据为什么读「生效值」而不是造慢请求：真实耗时受时钟粒度影响（Windows 上
// `time.Since` 可能返回 0，0 ≤ 1ns 会被判 satisfied —— 我第一版用例即因此假绿）。
// 直接断言装配后的 `Metrics.ApdexThreshold()` 才能确定性区分「接线了」与「没接线」。

import (
	"testing"
	"time"
)

func TestApdexThreshold_WiredFromConfig(t *testing.T) {
	t.Parallel()
	want := 123 * time.Millisecond
	_, _, h := newTestServerWithAllRoutesAndHandlers(t, func(c *Config) {
		c.ApdexThreshold = want
	})
	m := h.Metrics()
	if m == nil {
		t.Fatal("Metrics 未装配")
	}
	if got := m.ApdexThreshold(); got != want {
		t.Fatalf("apdex_threshold=%v 未生效（实际生效值 %v，说明 SetApdexThreshold 未接线）", want, got)
	}
}

// TestApdexThreshold_ZeroFallsBackToDefault 锁定零值语义：0 ⇒ 默认 500ms（不是 0）。
func TestApdexThreshold_ZeroFallsBackToDefault(t *testing.T) {
	t.Parallel()
	_, _, h := newTestServerWithAllRoutesAndHandlers(t, func(c *Config) {
		c.ApdexThreshold = 0
	})
	if got := h.Metrics().ApdexThreshold(); got != 500*time.Millisecond {
		t.Fatalf("apdex_threshold=0 应回落默认 500ms，实际 %v", got)
	}
}
