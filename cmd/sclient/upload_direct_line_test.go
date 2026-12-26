// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// TestDirectUploadDoneLine 锁定直传完成提示的**换行**：
// 旧代码把换行写成转义串（`"\n"`）⇒ 输出末尾是字面反斜杠+n，结果和其它命令的
// 行式输出不一致（脚本按行切会连带 `\n`）。
func TestDirectUploadDoneLine(t *testing.T) {
	t.Parallel()
	line := directUploadDoneLine("a.bin", "s3", "dir/a.bin")
	if !strings.HasSuffix(line, "\n") {
		t.Fatalf("应以真实换行结尾：%q", line)
	}
	if strings.Contains(line, `\n`) {
		t.Fatalf("不得包含字面反斜杠+n：%q", line)
	}
	if strings.Count(line, "\n") != 1 {
		t.Fatalf("应恰好一个换行：%q", line)
	}
}
