// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
	"github.com/spf13/cobra"
)

// NewCmdSearch 创建 search 命令的工厂函数。
// search 命令不依赖当前目录，因此不需要 state.State 参数。
func NewCmdSearch(factory clientfactory.Factory, ios cli.IOStreams) *cobra.Command {
	var (
		volume  string
		timeout time.Duration
		jsonOut bool
	)
	cmd := &cobra.Command{SilenceUsage: true, SilenceErrors: true,
		Use:   "search <keyword>",
		Short: "搜索文件",
		Long: `搜索 sproxy 服务端上名称匹配的文件。

		搜索关键字支持模糊匹配，例如：
		  sclient search report     # 搜索名称包含 "report" 的文件
		  sclient search .txt       # 搜索名称包含 .txt 的文件`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			svc, err := factory.NewClient(cmd)
			if err != nil {
				ios.WriteErrLine(errFmtInitClientPrint, err)
				return fmt.Errorf(errFmtInitClient, err)
			}

			res, err := svc.SearchFull(cmd.Context(), args[0], volume, timeout)
			if err != nil {
				ios.WriteErrLine("搜索失败: %v", err)
				return fmt.Errorf("搜索失败: %w", err)
			}

			if jsonOut {
				// JSON 必须带「不完整」标志：脚本否则无法区分「只有这些」与「被截断」。
				b, merr := json.Marshal(res)
				if merr != nil {
					return fmt.Errorf("序列化搜索结果: %w", merr)
				}
				ios.WriteOutLine("%s", string(b))
				return nil
			}

			printSearchText(cmd, ios, res)
			return nil
		},
	}
	cmd.Flags().StringVar(&volume, "volume", "", "只搜索指定卷（默认全部卷）")
	cmd.Flags().DurationVar(&timeout, "timeout", 0, "单卷搜索超时（默认 3s；慢外部卷可显式加长，上限 30s）")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "输出 JSON（含 truncated/partial 标志）")
	return cmd
}

// printSearchText 输出文本模式结果 + **不完整提示**（截断/部分失败必须可见，否则用户以为「就这些」）。
func printSearchText(cmd *cobra.Command, ios cli.IOStreams, res client.SearchResult) {
	fm := buildFormatterWithWriter(ios.Out, cmd)
	if len(res.Files) == 0 {
		fm.Println("no files found")
	} else {
		fm.PrintFileList(res.Files)
	}
	if res.Truncated {
		ios.WriteErrLine("提示：结果被单卷超时（默认 3s）截断，可能还有更多；可加 --timeout 或 --volume 定向搜索")
	}
	if res.Partial {
		ios.WriteErrLine("提示：部分卷读取失败（%s），结果可能不完整", strings.Join(res.FailedVolumes, ", "))
	}
}
