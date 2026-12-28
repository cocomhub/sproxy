// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"strings"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/cmd/sclient/internal/state"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
	"github.com/spf13/cobra"
)

// NewCmdLs 创建独立的 ls 命令工厂函数（Linux 习惯名；旧名 list 保留为别名）。
func NewCmdLs(factory clientfactory.Factory, ios cli.IOStreams, st *state.State) *cobra.Command {
	cmd := &cobra.Command{SilenceUsage: true, SilenceErrors: true,
		Use:     "ls [path]",
		Aliases: []string{"list"},
		Short:   "列出服务器上的文件/目录（Linux 习惯；支持卷 URI）",
		Long: `列出 sproxy 服务端上的文件（Linux 习惯名 ls；list 为等价别名）。
				默认列出当前目录的顶层文件；路径可写卷 URI（如 vault:/a/b）。
				使用 --offset 和 --limit 参数进行分页查询。`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if verr := validatePageFlags(cmd, 0); verr != nil {
				return verr
			}
			// 卷 URI 寻址（`<卷名>:/<路径>`；唯一寻址方式，无 --volume flag）。
			if err := applyVolumeContext(cmd, st, args); err != nil {
				return err
			}
			svc, err := factory.NewClient(cmd)
			if err != nil {
				ios.WriteErrLine(errFmtInitClientPrint, err)
				return fmt.Errorf(errFmtInitClient, err)
			}

			subdir := resolveListSubdir(cmd, args)

			files, err := listFetchFiles(cmd, svc, st, subdir)
			if err != nil {
				ios.WriteErrLine("列出文件失败: %v", err)
				return fmt.Errorf("列出文件失败: %w", err)
			}

			fm := buildFormatterWithWriter(ios.Out, cmd)
			switch {
			case len(files) > 0:
				fm.PrintFileList(files)
			default:
				// `--json` 下必须输出**合法 JSON**（`{"files":[],"total":0}`）——JSONFormatter
				// 的 Println 被刻意忽略，若直接 Println("no files found") 会输出空串（机器不可读）。
				if jsonOut, _ := cmd.Flags().GetBool("json"); jsonOut {
					fm.PrintFileList([]client.FileInfo{})
				} else {
					fm.Println("no files found")
				}
			}
			return nil
		},
	}
	cmd.Flags().String("subdir", "", "列出指定子目录下的文件")
	cmd.Flags().Int("offset", 0, "分页偏移量（从 0 开始）")
	cmd.Flags().Int("limit", 0, "分页返回条数上限（0 表示不限制）")
	return cmd
}

// resolveListSubdir 解析列目录目标：**`--subdir` flag 优先**（显式声明意图更强），
// 其次首个位置参数，缺省为空（顶层）。
//
// 2026-12 修复：此前只读位置参数、**完全忽略 `--subdir`** —— 而 `docs/cli.md` 与命令
// help 都承诺 `sclient list --subdir dir1`，用户传了 flag 会静默列出当前目录（功能失效
// 且无任何提示）。flag 存在性测试（cmd_test.go）只查了 Lookup，未能发现。
func resolveListSubdir(cmd *cobra.Command, args []string) string {
	if s, _ := cmd.Flags().GetString("subdir"); s != "" {
		return s
	}
	if len(args) > 0 {
		return args[0]
	}
	return ""
}

// listFetchFiles 按分页标记拉取文件列表：分页用 ListWithPagination，否则用 List；
// / 开头的 absolute subdir 绕过当前目录。返回原始错误由调用方包装。
func listFetchFiles(cmd *cobra.Command, svc *client.FileClient, st *state.State, subdir string) ([]client.FileInfo, error) {
	offset, _ := cmd.Flags().GetInt("offset")
	limit, _ := cmd.Flags().GetInt("limit")
	usePagination := offset > 0 || limit > 0
	var files []client.FileInfo
	var err error
	if usePagination {
		if !strings.HasPrefix(subdir, "/") {
			files, _, err = svc.ListWithPagination(cmd.Context(), offset, limit, st.CurrentDir, subdir)
		} else {
			files, _, err = svc.ListWithPagination(cmd.Context(), offset, limit, subdir)
		}
	} else {
		if !strings.HasPrefix(subdir, "/") {
			files, err = svc.List(cmd.Context(), st.CurrentDir, subdir)
		} else {
			files, err = svc.List(cmd.Context(), subdir)
		}
	}
	if err != nil {
		return nil, err
	}
	return files, nil
}
