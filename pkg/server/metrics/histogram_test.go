// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package metrics

// 桶语义（边界归首桶 / 累计不变式 / +Inf 不丢计 / nil 安全）在
// `internal/histogram` 的测试里锁定（2026-12-09 收敛：这套断言此前在这里重复一份，
// 与实现一起迁走后本文件只保留**服务端渲染**口径）。

import (
	"strings"
	"testing"
	"time"
)

func TestWriteHistogram_TextFormat(t *testing.T) {
	t.Parallel()

	th := []time.Duration{5 * time.Millisecond, 10 * time.Millisecond}
	buckets := []int64{1, 3, 5} // 累计计数；末位 +Inf = 5
	var b strings.Builder
	WriteHistogram(&b, "sproxy_request_duration_seconds", "HTTP request duration histogram",
		th, buckets, 42_000_000, 5)

	want := "" +
		"# HELP sproxy_request_duration_seconds HTTP request duration histogram\n" +
		"# TYPE sproxy_request_duration_seconds histogram\n" +
		"sproxy_request_duration_seconds_bucket{le=\"0.005\"} 1\n" +
		"sproxy_request_duration_seconds_bucket{le=\"0.01\"} 3\n" +
		"sproxy_request_duration_seconds_bucket{le=\"+Inf\"} 5\n" +
		"sproxy_request_duration_seconds_sum 0.042\n" +
		"sproxy_request_duration_seconds_count 5\n\n"
	if got := b.String(); got != want {
		t.Errorf("WriteHistogram 输出不匹配:\n--- got ---\n%s--- want ---\n%s", got, want)
	}
}
