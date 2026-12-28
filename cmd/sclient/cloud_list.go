// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"time"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
	"github.com/spf13/cobra"
)

// cloudTaskInfo 直接复用 client.CloudTask（服务端返回的完整字段，含 ETag/GroupID/FileMTime/时间戳）。
type cloudTaskInfo = client.CloudTask

// getCloudServerURL 已删除（2026-09-14）：它是 cloud_cancel/preview 时代的 server+凭据
// 解析助手，两者改用 clientfactory 统一装配后已无生产调用方（`make deadcode` 报 unreachable，
// 仅测试引用）。仍在服役的同源逻辑是 relay 族的 getHubServerURL（含 --hub 映射），其测试见
// relay_mgmt_test.go。

// NewCmdCloudList 创建 cloud list 命令的工厂函数。
func NewCmdCloudList(factory clientfactory.Factory, ios cli.IOStreams, cfgSvc ConfigProvider) *cobra.Command {
	cmd := &cobra.Command{SilenceUsage: true, SilenceErrors: true,
		Use:   "list",
		Short: "列出所有云端下载任务",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			svc, err := factory.NewClient(cmd)
			if err != nil {
				ios.WriteErrLine(errFmtInitClientPrint, err)
				return fmt.Errorf(errFmtInitClient, err)
			}

			watch, _ := cmd.Flags().GetBool("watch")
			interval, _ := cmd.Flags().GetDuration("interval")
			statusFilter, _ := cmd.Flags().GetString("status")
			offset, _ := cmd.Flags().GetInt("offset")
			limit, _ := cmd.Flags().GetInt("limit")
			if verr := validateCloudListFlags(cmd, watch, interval, offset, limit); verr != nil {
				return verr
			}
			if watch {
				return watchCloudList(cmd, svc, ios, statusFilter, offset, limit)
			}
			tasks, total, err := svc.ListCloudTasksWithTotal(cmd.Context(), statusFilter, offset, limit)
			if err != nil {
				return fmt.Errorf("获取云端下载任务列表失败: %w", err)
			}

			fm := buildFormatterWithWriter(ios.Out, cmd)
			// 分页时展示总数（total=0 时不显示，避免每次都在空列表旁打印 0）
			if total > 0 && (offset > 0 || limit > 0) {
				fm.Printf("云任务总数: %d", total)
			}
			if len(tasks) == 0 {
				fm.Println("暂无云端下载任务")
				return nil
			}

			// client.CloudTask 即 cloudTaskInfo（类型别名），直接透传完整字段
			fm.PrintCloudTaskList(tasks)
			return nil
		},
	}

	cmd.Flags().String("status", "", "按状态过滤（pending/downloading/completed/failed/cancelled/damaged——damaged 列出完整性损坏放行的已完成任务）")
	cmd.Flags().Int("offset", -1, "跳过前 N 条（默认 -1 不偏移）")
	cmd.Flags().Int("limit", 0, "返回条数上限（默认 0 返回全部）")
	cmd.Flags().Bool("watch", false, "持续刷新（每 --interval 重新拉取，Ctrl-C 退出）")
	cmd.Flags().Duration("interval", 5*time.Second, "watch 刷新间隔")

	return cmd
}

// validateCloudListFlags 校验分页 / 刷新参数的显式取值合法性：
// 负数或非正间隔必须报错，不得静默忽略（--limit -1 曾变「全部」、--watch --interval 0s 曾变 5s）。
func validateCloudListFlags(cmd *cobra.Command, watch bool, interval time.Duration, offset, limit int) error {
	if limit < 0 {
		return fmt.Errorf("--limit 不能为负数（收到 %d；0 = 全部）", limit)
	}
	if offset < -1 {
		return fmt.Errorf("--offset 不能小于 -1（收到 %d；-1 = 不偏移）", offset)
	}
	if watch && flagChanged(cmd, "interval") && interval <= 0 {
		return fmt.Errorf("--interval 必须大于 0（收到 %v）", interval)
	}
	return nil
}

// watchCloudList 持续刷新任务列表（`--watch`）：每 interval 重新拉取并按同一格式打印。
//
// 为什么（2026-11-21 P5）：失败/重试期间用户需要"盯着看"，此前只能反复手敲 list。
func watchCloudList(cmd *cobra.Command, svc *client.FileClient, ios cli.IOStreams, statusFilter string, offset, limit int) error {
	interval, _ := cmd.Flags().GetDuration("interval")
	if interval <= 0 {
		interval = 5 * time.Second
	}
	for {
		tasks, _, err := svc.ListCloudTasksWithTotal(cmd.Context(), statusFilter, offset, limit)
		if err != nil {
			return fmt.Errorf("获取云端下载任务列表失败: %w", err)
		}
		ios.WriteOutLine("── %s ──", time.Now().Format("15:04:05"))
		if len(tasks) == 0 {
			ios.WriteOutLine("暂无云端下载任务")
		} else {
			fm := buildFormatterWithWriter(ios.Out, cmd)
			fm.PrintCloudTaskList(tasks)
		}
		select {
		case <-cmd.Context().Done():
			return cmd.Context().Err()
		case <-time.After(interval):
		}
	}
}
