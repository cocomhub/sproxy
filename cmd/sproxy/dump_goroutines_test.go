// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// dump_goroutines_test.go 钉住「关停卡死可诊断」（2026-12-05）：
// SIGQUIT 与「Handlers.Close 超时」两条路径都会写 goroutine 快照；此前 SIGQUIT 被当普通
// 关停 ⇒ 真机挂死时完全拿不到栈，只能 kill -9。

import (
	"bytes"
	"strings"
	"testing"
)

func TestDumpGoroutines_WritesStacks(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	dumpGoroutines(&buf)
	out := buf.String()
	if !strings.Contains(out, "goroutine ") || !strings.Contains(out, ".go:") {
		t.Fatalf("快照应包含 goroutine 与运行时栈帧，实际前 200 字节: %q", firstN(out, 200))
	}
	if len(out) < 500 {
		t.Fatalf("快照过短（%d 字节），疑似未真正写出栈", len(out))
	}
}

func firstN(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
