// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// TestUploadFailureSummary 锁定并发上传的失败汇总**必须带原因**（与 download 的
// `remote: err` 对称）：只列路径时用户无法判断该重试、改名还是查配额。
func TestUploadFailureSummary(t *testing.T) {
	t.Parallel()
	if err := uploadFailureSummary(nil, 3); err != nil {
		t.Fatalf("无失败应返回 nil：%v", err)
	}
	err := uploadFailureSummary([]string{"a.bin: HTTP 409 已存在", "b.bin: 配额不足"}, 3)
	if err == nil {
		t.Fatal("应返回错误")
	}
	msg := err.Error()
	for _, want := range []string{"2/3", "a.bin: HTTP 409 已存在", "b.bin: 配额不足", "; "} {
		if !strings.Contains(msg, want) {
			t.Fatalf("汇总缺 %q：%s", want, msg)
		}
	}
}
