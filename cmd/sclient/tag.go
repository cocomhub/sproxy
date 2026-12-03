// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// tag.go 是 `sclient tag` 命令族：用户标签的**命令行全套能力**（2026-12 用户要求
// 「让 sclient 提供命令行全套 meta tags 能力」）。
//
// 语义对齐 `POST/GET /api/tags`：标签按文件存储，写是**整表覆盖**（服务端语义），
// 故 add/remove 在客户端读-改-写（先取当前标签，再提交新集合）。

package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/cmd/sclient/internal/state"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
	"github.com/spf13/cobra"
)

// tagApply 是 add/remove 共用的「读-改-写」实现（纯函数，便于测试）。
func tagApply(cur, delta []string, remove bool) []string {
	out := make([]string, 0, len(cur)+len(delta))
	out = append(out, cur...)
	for _, d := range delta {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		if remove {
			out = slices.DeleteFunc(out, func(x string) bool { return x == d })
			continue
		}
		if !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// NewCmdTag 创建 `tag` 命令族（show/add/remove/set/clear）。
func NewCmdTag(factory clientfactory.Factory, ios cli.IOStreams, st *state.State) *cobra.Command {
	cmd := &cobra.Command{SilenceUsage: true, SilenceErrors: true,
		Use:   "tag",
		Short: "管理文件用户标签（show/add/remove/set/clear）",
		Long: `查看与修改服务端文件的用户标签（随数据存储：本地卷 meta 桶 / 加密卷原生 meta）。

示例:
  sclient tag show a.txt                 # 查看标签
  sclient tag add a.txt red hot          # 追加（幂等）
  sclient tag remove a.txt hot           # 移除
  sclient tag set a.txt blue             # 整表覆盖
  sclient tag clear a.txt                # 清空`,
	}
	cmd.AddCommand(
		newTagShowCmd(factory, ios, st),
		newTagMutateCmd("add", "追加标签（幂等）", factory, ios, st, func(cur, d []string) []string { return tagApply(cur, d, false) }),
		newTagMutateCmd("remove", "移除标签", factory, ios, st, func(cur, d []string) []string { return tagApply(cur, d, true) }),
		newTagMutateCmd("set", "整表覆盖标签", factory, ios, st, func(_, d []string) []string { return tagApply(nil, d, false) }),
		newTagMutateCmd("clear", "清空标签", factory, ios, st, func(_, _ []string) []string { return nil }),
	)
	return cmd
}

func newTagShowCmd(factory clientfactory.Factory, ios cli.IOStreams, st *state.State) *cobra.Command {
	return &cobra.Command{SilenceUsage: true, SilenceErrors: true,
		Use:   "show <file>",
		Short: "查看文件的标签",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := applyVolumeContext(cmd, st, args); err != nil {
				return err
			}
			svc, err := factory.NewClient(cmd)
			if err != nil {
				ios.WriteErrLine(errFmtInitClientPrint, err)
				return fmt.Errorf(errFmtInitClient, err)
			}
			rel, rerr := st.ResolveRemotePath(args[0])
			if rerr != nil {
				ios.WriteErrLine("无效的路径: %v", rerr)
				return fmt.Errorf(errFmtInvalidPath, rerr)
			}
			tags, terr := svc.Tags(cmd.Context(), rel)
			if terr != nil {
				ios.WriteErrLine("读取标签失败: %v", terr)
				return fmt.Errorf("读取标签失败: %w", terr)
			}
			if len(tags) == 0 {
				fmt.Fprintln(ios.Out, "(无标签)")
				return nil
			}
			for _, t := range tags {
				fmt.Fprintln(ios.Out, t)
			}
			return nil
		},
	}
}

// tagMutate 是 add/remove/set/clear 的统一实现（纯函数决定新集合，便于测试）。
type tagMutate func(cur, delta []string) []string

func newTagMutateCmd(name, short string, factory clientfactory.Factory, ios cli.IOStreams,
	st *state.State, mutate tagMutate) *cobra.Command {
	return &cobra.Command{SilenceUsage: true, SilenceErrors: true,
		Use:   name + " <file> [tag...]",
		Short: short,
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTagMutate(cmd, factory, ios, st, name, mutate, args)
		},
	}
}

// runTagMutate 执行一次标签变更：解析目标 →（add/remove 时）读当前集合 → 计算 → 提交 → 输出。
func runTagMutate(cmd *cobra.Command, factory clientfactory.Factory, ios cli.IOStreams,
	st *state.State, name string, mutate tagMutate, args []string) error {
	if err := applyVolumeContext(cmd, st, args[:1]); err != nil {
		return err
	}
	svc, err := factory.NewClient(cmd)
	if err != nil {
		ios.WriteErrLine(errFmtInitClientPrint, err)
		return fmt.Errorf(errFmtInitClient, err)
	}
	rel, rerr := st.ResolveRemotePath(args[0])
	if rerr != nil {
		ios.WriteErrLine("无效的路径: %v", rerr)
		return fmt.Errorf(errFmtInvalidPath, rerr)
	}
	cur, cerr := currentTagsForMutate(cmd, svc, name, rel)
	if cerr != nil {
		ios.WriteErrLine("读取现有标签失败: %v", cerr)
		return fmt.Errorf("读取现有标签失败: %w", cerr)
	}
	next := mutate(cur, args[1:])
	if serr := svc.SetTags(cmd.Context(), rel, next); serr != nil {
		ios.WriteErrLine("更新标签失败: %v", serr)
		return fmt.Errorf("更新标签失败: %w", serr)
	}
	printTagResult(ios, rel, next)
	return nil
}

// currentTagsForMutate add/remove 需要当前集合（服务端是**整表覆盖**语义）；set/clear 不看旧值。
func currentTagsForMutate(cmd *cobra.Command, svc *client.FileClient, name, rel string) ([]string, error) {
	if name != "add" && name != "remove" {
		return nil, nil
	}
	tags, err := svc.Tags(cmd.Context(), rel)
	if err != nil {
		return nil, err
	}
	return tags, nil
}

// printTagResult 输出变更结果（空集合走"已清空"文案）。
func printTagResult(ios cli.IOStreams, rel string, tags []string) {
	if len(tags) == 0 {
		fmt.Fprintf(ios.Out, "标签已清空: %s\n", rel)
		return
	}
	fmt.Fprintf(ios.Out, "标签已更新: %s → [%s]\n", rel, strings.Join(tags, ", "))
}
