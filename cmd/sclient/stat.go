// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/spf13/cobra"
)

// NewCmdStat 创建 stat 命令：无参显示本地 client 状态；server 显示远端服务状态。
// 原 stat <file> 文件元信息功能迁移至 meta。
func NewCmdStat(factory clientfactory.Factory, ios cli.IOStreams, cfgSvc ConfigProvider) *cobra.Command {
	cmd := &cobra.Command{SilenceUsage: true, SilenceErrors: true,
		Use:   "stat [server]",
		Short: "显示本地 client 或远端服务状态",
		Args:  cobra.MaximumNArgs(1),
	}
	cmd.AddCommand(NewCmdStatServer(factory, ios))
	cmd.RunE = func(c *cobra.Command, args []string) error {
		// **不静默忽略参数**（2026-12-10 实测踩坑）：`stat <file>` 曾接受任意参数但只打印
		// client 状态 ⇒ 用户以为在查该文件。文件元信息已迁移到 `meta`，这里明确指路。
		if len(args) == 1 && args[0] != "server" {
			return fmt.Errorf("stat 只接受 `server` 子命令（远端统计）；文件元信息请用 `sclient meta %s`", args[0])
		}
		cfg, err := cfgSvc.LoadConfig()
		if err != nil {
			return err
		}
		ios.WriteOutLine("server_url: %s", cfg.ServerURL)
		ios.WriteOutLine("version: %s (build: %s)", Version, BuildAt)
		return nil
	}
	return cmd
}

// NewCmdStatServer 创建 stat server 命令：查询远端服务统计。
//
// 与 `stats` 是同一能力的不同入口（唯一实现见 stats.go#newStatsCommand）。
func NewCmdStatServer(factory clientfactory.Factory, ios cli.IOStreams) *cobra.Command {
	return newStatsCommand(factory, ios, "server", "显示远端服务状态", "获取服务器统计失败")
}
