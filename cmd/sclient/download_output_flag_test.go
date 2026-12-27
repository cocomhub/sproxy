// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// TestValidateDownloadArgs_OutputFlagOnlyAllowed 确认「只给 --output（无位置 output）」仍放行
// （互斥校验只在两者同时给时触发）。
func TestValidateDownloadArgs_OutputFlagOnlyAllowed(t *testing.T) {
	t.Parallel()
	cmd := &cobra.Command{}
	cmd.Flags().StringP("output", "o", "", "")
	if err := cmd.Flags().Set("output", "out.bin"); err != nil {
		t.Fatal(err)
	}
	// 经 Split 构造（而非字面量 `[]string{"v/a.bin"}`）：字面量 1 元切片会让 gosec 的
	// G602 对 validateDownloadArgs 内的 `args[1]` 产生跨调用误报（ssa 常量传播）。
	args := strings.Split("v/a.bin", ",")
	if err := validateDownloadArgs(cmd, args); err != nil {
		t.Fatalf("只给 --output 应放行：%v", err)
	}
}
