// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// issues_retry.go：`sclient issues-retry` —— 把事项**重新排队**（不是"标记已解决"）。
//
// 场景（真机 2026-12-07）：运维补齐了自动修复能力（`repair_auto_backup_dir` / 账号区 / 新版本
// 修掉了某个失败原因），此前转 `needs_human` 的事项需要一键重排；旧做法是逐条 `issues-resolve`
// 再触发全量审计重报——语义不诚实（把未修的说成已解决）且绕远路。
//
// 纪律：批量必须显式限定范围（`--all` + `--kind`），默认 **dry-run 预览**。

import (
	"context"
	"fmt"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
	"github.com/spf13/cobra"
)

// retryOpts 是 `issues-retry` 的参数（S107：参数收敛为结构体）。
type retryOpts struct {
	kind   string
	status string
	all    bool
	dryRun bool
	limit  int
	// force 显式把「审计上报时记为不可重试」的事项改为可重试（能力补齐后才用）。
	force bool
}

// NewCmdIssuesRetry 创建 `issues-retry`：把匹配的事项重新排队。
func NewCmdIssuesRetry(factory clientfactory.Factory, ios cli.IOStreams) *cobra.Command {
	var o retryOpts
	cmd := &cobra.Command{SilenceUsage: true, SilenceErrors: true,
		Use:   "issues-retry [id...]",
		Short: "把事项重新排队（能力补齐后一键重跑，不是标记已解决）",
		Long: "把 needs_human/resolved 的事项重置为「待重试」（清空重试额度与错误）。\n" +
			"批量必须用 --all 且 --kind 限定类型（默认 dry-run 预览）。",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runIssuesRetry(cmd, ios, factory, args, o)
		},
	}
	cmd.Flags().StringVar(&o.kind, "kind", "", "事项类型（--all 时必填，如 blob_chunk_missing）")
	cmd.Flags().StringVar(&o.status, "status", "", "只处理该状态（默认 needs_human+resolved）")
	cmd.Flags().BoolVar(&o.all, "all", false, "处理匹配该 kind 的全部事项（需 --kind）")
	cmd.Flags().BoolVar(&o.dryRun, "dry-run", true, "只预览；--dry-run=false 才执行")
	cmd.Flags().IntVar(&o.limit, "limit", 0, "最多处理多少条（0=不限）")
	cmd.Flags().BoolVar(&o.force, "force", false, "连「不可重试」标记一起清除（能力补齐后使用；默认不动）")
	return cmd
}

// runIssuesRetry 执行单条或批量重排。
func runIssuesRetry(cmd *cobra.Command, ios cli.IOStreams, factory clientfactory.Factory,
	args []string, o retryOpts) error {
	// 参数先校验（fail fast，不建客户端、不打网络）。
	if len(args) == 0 {
		if !o.all {
			return fmt.Errorf("请给出事项 id，或用 --all（需配 --kind）批量重排")
		}
		if o.kind == "" {
			return fmt.Errorf("批量重排必须用 --kind 限定类型（防误重排整张清单）")
		}
	}
	c, err := factory.NewClient(cmd)
	if err != nil {
		return fmt.Errorf(errFmtInitClient, err)
	}
	ids, perr := resolveRetryIDs(cmd, c, args, o)
	if perr != nil {
		return perr
	}
	if len(ids) == 0 {
		ios.WriteOutLine("没有匹配的事项（kind=%s status=%s）", o.kind, o.status)
		return nil
	}
	if o.dryRun {
		ios.WriteOutLine("dry-run：将重排 %d 条；加 --dry-run=false 执行", len(ids))
		for _, id := range ids {
			ios.WriteOutLine("  - %s", id)
		}
		return nil
	}
	var okCount, failCount int
	for _, id := range ids {
		if rerr := c.ReopenIssue(cmd.Context(), id, o.force); rerr != nil {
			failCount++
			ios.WriteErrLine("  ✗ %s: %v", id, rerr)
			continue
		}
		okCount++
	}
	ios.WriteOutLine("已重排 %d 条，失败 %d 条（下一轮调度会自动重跑）", okCount, failCount)
	if failCount > 0 {
		return fmt.Errorf("批量重排部分失败（%d 条）", failCount)
	}
	return nil
}

// resolveRetryIDs 决定本次要重排哪些 id：显式 id 原样返回；`--all` 时按 kind/status 拉取。
func resolveRetryIDs(cmd *cobra.Command, c issueLister, args []string, o retryOpts) ([]string, error) {
	if len(args) > 0 {
		return args, nil
	}
	return collectRetryTargets(cmd, c, o)
}

// issueLister 是批量重排所需的最小客户端能力（便于测试替换）。
type issueLister interface {
	ListIssues(ctx context.Context, q client.IssueListQuery) (*client.IssueListResponse, error)
}

// collectRetryTargets 拉取待重排的事项 id（批量路径）。
func collectRetryTargets(cmd *cobra.Command, c issueLister, o retryOpts) ([]string, error) {
	statuses := []string{o.status}
	if o.status == "" {
		statuses = []string{"needs_human", "resolved"}
	}
	var ids []string
	for _, status := range statuses {
		resp, lerr := c.ListIssues(cmd.Context(), client.IssueListQuery{Status: status, Kind: o.kind})
		if lerr != nil {
			return nil, fmt.Errorf("查询事项失败（status=%s）: %w", status, lerr)
		}
		for _, it := range resp.Items {
			ids = append(ids, it.ID)
			if o.limit > 0 && len(ids) >= o.limit {
				return ids, nil
			}
		}
	}
	return ids, nil
}
