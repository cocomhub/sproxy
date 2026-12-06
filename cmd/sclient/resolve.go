// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// resolve.go：`sclient resolve <url>` —— 走服务端解析器把「分享页/磁力」换成直链与文件清单（2026-12-06）。
//
// 背景：服务端已有 `GET /api/resolve`（`pkg/downloader.URLResolver` 扩展，pikpak/keepshare 等），
// SDK 也有 `FileClient.ResolveURL`，但 **CLI 没有入口** ⇒ 排障/修复时（如 `repair-chunks --source-url`
// 需要直链）只能手写签名请求。本命令补齐只读查询。

import (
	"encoding/json"
	"fmt"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
	"github.com/spf13/cobra"
)

// NewCmdResolve 创建 `sclient resolve <url>` 命令。
func NewCmdResolve(factory clientfactory.Factory, ios cli.IOStreams) *cobra.Command {
	var (
		jsonOut    bool
		pickName   string
		pickSize   int64
		directOnly bool
	)
	cmd := &cobra.Command{SilenceUsage: true, SilenceErrors: true,
		Use:   "resolve <url>",
		Short: "解析分享页/磁力为直链与文件清单（只读）",
		Long: `调用服务端解析器（GET /api/resolve）把 URL 换成资源信息：直链、文件名、大小、文件清单。

用途：排障、以及为 ` + "`volume repair-chunks --source-url`" + ` 取直链。

--pick-name/--pick-size 用于**多文件分享中精确挑一个**（与 repair 的唯一性命中规则一致）：
给定时要求恰好命中一条，否则报错（不猜）。`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := factory.NewClient(cmd)
			if err != nil {
				return fmt.Errorf(errFmtInitClient, err)
			}
			info, rerr := c.ResolveURL(cmd.Context(), args[0])
			if rerr != nil {
				ios.WriteErrLine("解析失败: %v", rerr)
				return rerr
			}
			if jsonOut {
				b, _ := json.MarshalIndent(info, "", "  ")
				ios.WriteOutLine("%s", string(b))
				return nil
			}
			printResolve(ios, info, pickName, pickSize, directOnly)
			return nil
		},
	}
	cmd.Flags().BoolVar(&jsonOut, "json", false, "输出原始 JSON")
	cmd.Flags().StringVar(&pickName, "pick-name", "", "多文件分享中按文件名精确挑选（要求唯一命中）")
	cmd.Flags().Int64Var(&pickSize, "pick-size", 0, "配合 --pick-name 用大小二次确认（0 = 不校验）")
	cmd.Flags().BoolVar(&directOnly, "direct-only", false, "只输出直链（便于管道喂给其它命令）")
	return cmd
}

// printResolve 打印解析结果（默认人读；`--direct-only` 只打直链）。
func printResolve(ios cli.IOStreams, info *client.ResolveInfo, pickName string, pickSize int64, directOnly bool) {
	if info == nil {
		ios.WriteErrLine("解析结果为空")
		return
	}
	if pickName != "" || pickSize > 0 {
		link, err := pickDirect(info, pickName, pickSize)
		if err != nil {
			ios.WriteErrLine("挑选失败: %v", err)
			return
		}
		if directOnly {
			ios.WriteOutLine("%s", link)
			return
		}
		ios.WriteOutLine("选中直链: %s", link)
		return
	}
	if directOnly {
		printSingleDirect(ios, info)
		return
	}
	printResolveSummary(ios, info)
}

// printSingleDirect 只输出单一直链（多文件分享没有单一直链 ⇒ 提示改用 --pick-name）。
func printSingleDirect(ios cli.IOStreams, info *client.ResolveInfo) {
	if info.URL == "" {
		ios.WriteErrLine("该解析结果没有单一直链（多文件分享请用 --pick-name）")
		return
	}
	ios.WriteOutLine("%s", info.URL)
}

// printResolveSummary 人读摘要（类型 / 直链 / 文件清单）。
func printResolveSummary(ios cli.IOStreams, info *client.ResolveInfo) {
	ios.WriteOutLine("类型: %s", orDash(info.Kind))
	if info.URL != "" {
		ios.WriteOutLine("直链: %s", info.URL)
	}
	if info.Filename != "" {
		ios.WriteOutLine("文件: %s (%d 字节)", info.Filename, info.Size)
	}
	if len(info.Files) == 0 {
		return
	}
	ios.WriteOutLine("文件清单（%d 个）:", len(info.Files))
	for _, f := range info.Files {
		ios.WriteOutLine("  - %s  %d 字节  %s", f.Name, f.Size, orDash(f.DirectLink))
	}
}

// pickDirect 在多文件分享中按 name(+size) 精确挑选**唯一**直链（0/多命中都报错，不猜）。
func pickDirect(info *client.ResolveInfo, name string, size int64) (string, error) {
	if info.URL != "" && len(info.Files) == 0 {
		if size > 0 && info.Size > 0 && info.Size != size {
			return "", fmt.Errorf("解析结果大小不匹配（解析=%d, 期望=%d）", info.Size, size)
		}
		return info.URL, nil
	}
	var hits []string
	for _, f := range info.Files {
		if f.DirectLink == "" {
			continue
		}
		if name != "" && f.Name != name {
			continue
		}
		if size > 0 && f.Size > 0 && f.Size != size {
			continue
		}
		hits = append(hits, f.DirectLink)
	}
	switch len(hits) {
	case 1:
		return hits[0], nil
	case 0:
		return "", fmt.Errorf("没有匹配的文件（name=%q size=%d）", name, size)
	default:
		return "", fmt.Errorf("有 %d 个候选匹配（无法唯一确定，请补充 --pick-size）", len(hits))
	}
}
