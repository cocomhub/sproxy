// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// issues.go：`sclient issues` —— 待处理事项运维面 CLI（2026-12-06）。
//
// 背景：事项（issues）是运维核心面（缺块/读失败/待复核 md5/云端失败…），但此前**只有**
// `/api/issues` 与 Web UI 能看 ⇒ 真机验证时「sclient 没有 issues 子命令」，运维只能开浏览器或
// 手写签名请求。本命令补齐只读查询 + 汇总，并支持按状态/类型/卷过滤与 `--json`。

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
	"github.com/spf13/cobra"
)

// NewCmdIssues 创建 `sclient issues` 命令。
func NewCmdIssues(factory clientfactory.Factory, ios cli.IOStreams) *cobra.Command {
	var (
		status  string
		kind    string
		volume  string
		limit   int
		jsonOut bool
	)
	cmd := &cobra.Command{SilenceUsage: true, SilenceErrors: true,
		Use:   "issues",
		Short: "列出待处理事项（缺块/读失败/待复核等；只读）",
		Long: `列出服务端的**待处理事项**（运维面，只读）。

事项来自各域的自动发现：数据分块缺失（blob_chunk_missing）、读取失败、md5 未收敛、
写入后远端不可见（待复核）、目录 meta 残留、云端下载失败等。每条含**详细原因**与
` + "`retryable`" + `（true = 引擎会自动重试；false = 需人工处理）。

过滤：--status（pending/retrying/needs_human/resolved）、--kind、--volume。
输出：默认表格（状态/次数/类型/对象 + 原因摘要）；--json 输出原始响应。`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if verr := validateNegativeLimit(cmd); verr != nil {
				return verr
			}
			c, err := factory.NewClient(cmd)
			if err != nil {
				return fmt.Errorf(errFmtInitClient, err)
			}
			resp, lerr := c.ListIssues(cmd.Context(), client.IssueListQuery{
				Status: status, Kind: kind, Volume: volume,
			})
			if lerr != nil {
				ios.WriteErrLine("查询事项失败: %v", lerr)
				return lerr
			}
			if jsonOut {
				b, _ := json.MarshalIndent(resp, "", "  ")
				ios.WriteOutLine("%s", string(b))
				return nil
			}
			printIssues(ios, resp, limit)
			return nil
		},
	}
	cmd.Flags().StringVar(&status, "status", "", "按状态过滤（pending/retrying/needs_human/resolved）")
	cmd.Flags().StringVar(&kind, "kind", "", "按类型过滤（如 blob_chunk_missing）")
	cmd.Flags().StringVar(&volume, "volume", "", "按卷过滤")
	cmd.Flags().IntVar(&limit, "limit", 50, "最多打印条数（0 = 全部）")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "输出原始 JSON")
	return cmd
}

// printIssues 打印汇总 + 逐条事项（表格）。
func printIssues(ios cli.IOStreams, resp *client.IssueListResponse, limit int) {
	ios.WriteOutLine("事项总数: %d", resp.Total)
	if len(resp.Stats) > 0 {
		// 稳定顺序（map 遍历随机）：按状态名排序后输出。
		keys := make([]string, 0, len(resp.Stats))
		for k := range resp.Stats {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("%s=%d", k, resp.Stats[k]))
		}
		ios.WriteOutLine("状态汇总: %s", joinComma(parts))
	}
	items := resp.Items
	if limit > 0 && len(items) > limit {
		ios.WriteOutLine("（仅显示前 %d 条，共 %d 条；用 --limit 0 显示全部）", limit, len(items))
		items = items[:limit]
	}
	for _, it := range items {
		retry := "人工"
		if it.Retryable {
			retry = "自动重试"
		}
		ios.WriteOutLine("- [%s] %s vol=%s object=%s attempts=%d occurrences=%d (%s)",
			it.Status, it.Kind, orDash(it.Volume), orDash(it.Path), it.Attempts, it.Occurrences, retry)
		if it.Detail != "" {
			ios.WriteOutLine("    %s", it.Detail)
		}
		// `last_error` 是「为什么没自动修好」的直接答案（不适用/失败原因），比 detail 更可操作。
		if it.LastError != "" {
			ios.WriteOutLine("    最近错误: %s", it.LastError)
		}
	}
}

// joinComma 拼接（避免为一行引入 strings.Join 的依赖歧义）。
func joinComma(parts []string) string {
	var out strings.Builder
	for i, p := range parts {
		if i > 0 {
			out.WriteString(", ")
		}
		out.WriteString(p)
	}
	return out.String()
}
