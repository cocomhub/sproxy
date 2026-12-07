// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/spf13/cobra"
)

// NewCmdStats 创建 stats 命令的工厂函数（使用依赖注入的 Factory 创建客户端）。
func NewCmdStats(factory clientfactory.Factory, ios cli.IOStreams) *cobra.Command {
	return newStatsCommand(factory, ios, "stats", "显示服务器统计信息", "获取统计信息失败")
}

// newStatsCommand 是 `stats` 与 `stat server` 的**唯一实现**（2026-12-05 收敛）：
// 两个命令做的是同一件事（GetStats + PrintStats），此前各写一份逐字相同的 RunE，
// 差别只在 Use / Short / 错误前缀。
func newStatsCommand(factory clientfactory.Factory, ios cli.IOStreams, use, short, errPrefix string) *cobra.Command {
	return &cobra.Command{SilenceUsage: true, SilenceErrors: true,
		Use:   use,
		Short: short,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			svc, err := factory.NewClient(cmd)
			if err != nil {
				return err
			}

			stats, err := svc.GetStats(cmd.Context())
			if err != nil {
				return fmt.Errorf("%s: %w", errPrefix, err)
			}

			fm := buildFormatterWithWriter(ios.Out, cmd)
			fm.PrintStats(stats)
			return nil
		},
	}
}
