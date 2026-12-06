// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// issues_resolve.go：`sclient issues-resolve` —— 事项的人工处置闭环（2026-12-06）。
//
// 背景：`/api/issues/resolve` 要求 `note`（写明人工处置方式，供审计）——此前只有 Web UI 能调，
// CLI 只能查询不能闭环，运维（尤其脚本化场景）无法在终端完成「查 → 修 → 标记完成」。

import (
	"fmt"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/spf13/cobra"
)

// NewCmdIssuesResolve 创建 `sclient issues-resolve <id> --note <说明>` 命令；
// 加 `--all --kind <type>` 则**批量**闭环（范围必须显式限定，防误清整张清单）。
func NewCmdIssuesResolve(factory clientfactory.Factory, ios cli.IOStreams) *cobra.Command {
	var (
		note   string
		all    bool
		kind   string
		volume string
		status string
		dryRun bool
		limit  int
	)
	cmd := &cobra.Command{SilenceUsage: true, SilenceErrors: true,
		Use:   "issues-resolve [<id>] [--note <说明>] [--all --kind <type>]",
		Short: "把事项标记为已处置（需写说明，落审计）",
		Long: `把一条待处理事项标记为已处置（人工闭环）。

只改**状态**，不动存储数据：真正的修复由人工或自动修复完成后再标记。
--note 必填（写明处置方式），服务端会记入审计（action=issue_resolve）。

id 取自 ` + "`sclient issues`" + ` 输出的 id / ` + "`--json`" + ` 的 items[].id。`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if all || len(args) == 0 {
				return runResolveMany(cmd, ios, factory, resolveManyOpts{
					kind: kind, volume: volume, status: status, note: note, dryRun: dryRun, limit: limit,
				})
			}
			if note == "" {
				return fmt.Errorf("必须提供 --note（写明人工处置方式，供审计）")
			}
			c, err := factory.NewClient(cmd)
			if err != nil {
				return fmt.Errorf(errFmtInitClient, err)
			}
			if rerr := c.ResolveIssue(cmd.Context(), args[0], note); rerr != nil {
				ios.WriteErrLine("标记失败: %v", rerr)
				return rerr
			}
			ios.WriteOutLine("已标记为已处置: %s", args[0])
			return nil
		},
	}
	cmd.Flags().StringVar(&note, "note", "", "处置说明（必填；写入审计）")
	cmd.Flags().BoolVar(&all, "all", false, "批量闭环（必须配合 --kind 限定范围；默认 dry-run）")
	cmd.Flags().StringVar(&kind, "kind", "", "批量模式的类型过滤（如 blob_chunk_missing）")
	cmd.Flags().StringVar(&volume, "volume", "", "批量模式的卷过滤（可选）")
	cmd.Flags().StringVar(&status, "status", "needs_human", "批量模式的状态过滤（默认 needs_human）")
	cmd.Flags().BoolVar(&dryRun, "dry-run", true, "批量模式只预览（默认 true；写须显式 --dry-run=false）")
	cmd.Flags().IntVar(&limit, "limit", 0, "批量模式最多处理条数（0 = 全部）")
	return cmd
}
