// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// dedup.go 实现 `dedup` 子命令：查询重复文件发现报告（只读）。
//
// 服务端端点：GET /api/dedup/report
//   - mode=ledger（默认）：台账快照（瞬时；仅 dedup.enabled=true 时非空，duplicate_bytes 恒 0）；
//   - mode=scan：全量扫描（权威，支持 --volume 外部卷、--subdir、--max-files）。

import (
	"encoding/json"
	"fmt"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
	"github.com/cocomhub/sproxy/pkg/units/sizex"
	"github.com/spf13/cobra"
)

type dedupOptions struct {
	Mode     string
	Subdir   string
	Owner    string
	Volume   string
	MaxFiles int
}

func newCmdDedup(factory clientfactory.Factory, ios cli.IOStreams) *cobra.Command {
	opts := dedupOptions{}
	cmd := &cobra.Command{
		SilenceUsage:  true,
		SilenceErrors: true,
		Use:           "dedup",
		Short:         "查找重复文件（台账快照 / 全量扫描）",
		Args:          cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			svc, err := factory.NewClient(cmd)
			if err != nil {
				ios.WriteErrLine(errFmtInitClientPrint, err)
				return fmt.Errorf(errFmtInitClient, err)
			}
			rep, err := svc.GetDedupReport(cmd.Context(), client.DedupReportOptions{
				Mode: opts.Mode, Subdir: opts.Subdir, Owner: opts.Owner, Volume: opts.Volume, MaxFiles: opts.MaxFiles,
			})
			if err != nil {
				return err
			}
			jsonOut, _ := cmd.Flags().GetBool("json")
			if jsonOut {
				enc := json.NewEncoder(ios.Out)
				enc.SetIndent("", "  ")
				return enc.Encode(rep)
			}
			writeDedupReport(ios, rep)
			return nil
		},
	}
	cmd.Flags().StringVar(&opts.Mode, "mode", "ledger", "报告模式：ledger（台账快照）|scan（全量扫描）")
	cmd.Flags().StringVar(&opts.Subdir, "subdir", "", "scan 模式下 user 桶内相对子目录")
	cmd.Flags().StringVar(&opts.Owner, "owner", "", "目标 owner（仅 admin 可指定；缺省=当前用户）")
	cmd.Flags().StringVar(&opts.Volume, "volume", "", "目标卷名（缺省=默认卷根；scan 支持外部卷）")
	cmd.Flags().IntVar(&opts.MaxFiles, "max-files", 0, "scan 文件数上限（0=服务端默认）")
	return cmd
}

func writeDedupReport(ios cli.IOStreams, rep *client.DedupReport) {
	ios.WriteOutLine("模式：%s  owner：%s", rep.Mode, rep.Owner)
	ios.WriteOutLine("扫描：%d 文件，总大小 %s；重复组 %d 个，可回收 %s",
		rep.ScannedFiles, sizex.FormatHuman(rep.TotalBytes), len(rep.Groups), sizex.FormatHuman(rep.DuplicateBytes))
	if rep.Truncated {
		ios.WriteOutLine("提示：扫描已截断（达到上限或超时），报告仅为已扫描部分。")
	}
	for _, e := range rep.Errors {
		ios.WriteOutLine("  扫描错误：%s: %s", e.Rel, e.Reason)
	}
	for _, g := range rep.Groups {
		ios.WriteOutLine("重复组 %s（%s，%d 个引用）：", g.Checksum, sizex.FormatHuman(g.Size), len(g.Refs))
		for _, ref := range g.Refs {
			if ref.Volume != "" {
				ios.WriteOutLine("  [%s] %s", ref.Volume, ref.Rel)
			} else {
				ios.WriteOutLine("  %s", ref.Rel)
			}
		}
	}
	if len(rep.Groups) == 0 {
		ios.WriteOutLine("未发现重复文件。")
	}
}
