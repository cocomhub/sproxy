// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// issues_resolve_many.go：`sclient issues-resolve --all` —— 批量闭环（2026-12-06）。
//
// 场景：人工修复完一批（如 `repair-chunks --from-parity` 跑完 20 个文件）后，逐条敲 20 次
// `issues-resolve <id>` 不现实。批发闭环必须**显式限定范围**（`--kind` 必填 + `--dry-run` 预览），
// 避免一条 `--all` 误清整张清单。

import (
	"fmt"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
	"github.com/spf13/cobra"
)

// resolveManyOpts 是批量闭环的参数（S107：参数收敛为结构体）。
type resolveManyOpts struct {
	kind   string
	volume string
	status string
	note   string
	dryRun bool
	limit  int
}

// runResolveMany 批量把匹配的事项标记为已处置。
func runResolveMany(cmd *cobra.Command, ios cli.IOStreams, factory clientfactory.Factory, o resolveManyOpts) error {
	if o.kind == "" {
		return fmt.Errorf("批量闭环必须用 --kind 限定类型（防误清整张清单）")
	}
	if o.note == "" {
		return fmt.Errorf("必须提供 --note（写明处置方式，写入审计）")
	}
	c, err := factory.NewClient(cmd)
	if err != nil {
		return fmt.Errorf(errFmtInitClient, err)
	}
	status := o.status
	if status == "" {
		status = "needs_human" // 默认只清理「需人工」项（最常见场景）
	}
	resp, lerr := c.ListIssues(cmd.Context(), client.IssueListQuery{Status: status, Kind: o.kind, Volume: o.volume})
	if lerr != nil {
		ios.WriteErrLine("查询事项失败: %v", lerr)
		return lerr
	}
	targets := resp.Items
	if o.limit > 0 && len(targets) > o.limit {
		targets = targets[:o.limit]
	}
	if len(targets) == 0 {
		ios.WriteOutLine("没有匹配的事项（kind=%s status=%s）", o.kind, status)
		return nil
	}
	if o.dryRun {
		ios.WriteOutLine("dry-run：将标记 %d 条（kind=%s status=%s）；加 --dry-run=false 执行", len(targets), o.kind, status)
		for _, it := range targets {
			ios.WriteOutLine("  - %s  %s  %s", it.ID, it.Path, it.LastError)
		}
		return nil
	}
	var okCount, failCount int
	for _, it := range targets {
		if rerr := c.ResolveIssue(cmd.Context(), it.ID, o.note); rerr != nil {
			failCount++
			ios.WriteErrLine("  ✗ %s: %v", it.ID, rerr)
			continue
		}
		okCount++
	}
	ios.WriteOutLine("已标记 %d 条，失败 %d 条", okCount, failCount)
	if failCount > 0 {
		return fmt.Errorf("批量闭环部分失败（%d 条）", failCount)
	}
	return nil
}
