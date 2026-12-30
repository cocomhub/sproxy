// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"

	"github.com/spf13/cobra"
)

// validatePageFlags 校验 list/group-list 分页 flag 的显式取值：
// `--offset` 不得小于 offsetMin（0 = 从首条；-1 = 默认不偏移哨兵），`--limit` 不得为负
// （0 = 全部）。非法负数必须报错——否则 client 只在 `offset>=0/limit>0` 时发送参数，
// 负值会被静默当「未设置」丢弃（返回全量/不偏移）。
func validatePageFlags(cmd *cobra.Command, offsetMin int) error {
	if offset, _ := cmd.Flags().GetInt("offset"); offset < offsetMin {
		return fmt.Errorf("--offset 不能小于 %d（收到 %d）", offsetMin, offset)
	}
	if limit, _ := cmd.Flags().GetInt("limit"); limit < 0 {
		return fmt.Errorf("--limit 不能为负数（收到 %d；0 = 全部）", limit)
	}
	return nil
}

// validateNegativeLimit 校验仅有 `--limit` 的命令（如 issues）拒绝负数。
func validateNegativeLimit(cmd *cobra.Command) error {
	if limit, _ := cmd.Flags().GetInt("limit"); limit < 0 {
		return fmt.Errorf("--limit 不能为负数（收到 %d）", limit)
	}
	return nil
}

// validateNonNegativeIntFlag 校验显式整数 flag 不得为负（0 为各命令约定的合法哨兵值，
// 如 --concurrency 0 = 不限制）；负数若静默按 <=0 处理会扩大并发/改变语义。
func validateNonNegativeIntFlag(cmd *cobra.Command, name, zeroMeaning string) error {
	v, _ := cmd.Flags().GetInt(name)
	if v < 0 {
		return fmt.Errorf("--%s 不能为负数（收到 %d；%s）", name, v, zeroMeaning)
	}
	return nil
}
