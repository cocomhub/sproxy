// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/cmd/sclient/internal/state"
	"github.com/cocomhub/sproxy/cmd/sclient/internal/volumectx"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
	"github.com/spf13/cobra"
)

// NewCmdShare 创建 share 命令的工厂函数。
// st 用于**卷 URI 寻址**（`share create vault:/docs/x.txt`）与「当前工作目录所在卷」默认上下文
// ——与 ls/du/download 等命令同一套卷寻址（用户口径：卷 URI 是唯一寻址方式，无 --volume flag）。
func NewCmdShare(factory clientfactory.Factory, ios cli.IOStreams, st *state.State) *cobra.Command {
	cmd := &cobra.Command{SilenceUsage: true, SilenceErrors: true,
		Use:   "share",
		Short: "文件分享管理",
		Run: func(cmd *cobra.Command, args []string) {
			_ = cmd.Help()
		},
	}
	cmd.AddCommand(NewCmdShareCreate(factory, ios, st))
	cmd.AddCommand(NewCmdShareList(factory, ios))
	cmd.AddCommand(NewCmdShareRevoke(factory, ios))
	return cmd
}

// NewCmdShareCreate 创建 share create 命令的工厂函数。
func NewCmdShareCreate(factory clientfactory.Factory, ios cli.IOStreams, st *state.State) *cobra.Command {
	cmd := &cobra.Command{SilenceUsage: true, SilenceErrors: true,
		Use:   "create <filename>",
		Short: "创建文件分享链接",
		Long: "创建文件分享链接。" +
			"\n\n卷寻址：支持卷 URI（`share create vault:/docs/x.txt`）与「当前工作目录所在卷」" +
			"（`cd vault:/` 后直接 `share create docs/x.txt`）；两者皆无 = 服务端自动定位" +
			"（本地卷优先，未命中再扫外部卷/加密卷）。多卷存在同名文件时应显式指定卷。",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			// 卷 URI 寻址（`<卷名>:/<路径>` ⇒ 卷上下文 + 纯路径；与 ls/du/download 同规约）。
			if err := applyVolumeContext(cmd, st, args); err != nil {
				return err
			}
			filename, ferr := resolveShareCreateFilename(st, args[0])
			if ferr != nil {
				ios.WriteErrLine("无效的路径: %v", ferr)
				return fmt.Errorf("无效的路径: %w", ferr)
			}
			svc, err := factory.NewClient(cmd)
			if err != nil {
				return err
			}
			shareOpts, err := shareCreateOptions(cmd)
			if err != nil {
				return err
			}
			// 卷上下文 → 分享请求的 volume（空 = 服务端自动定位，旧行为不变）。
			if vol, ok := volumectx.From(cmd.Context()); ok && vol != "" {
				shareOpts = append(shareOpts, client.WithShareVolume(vol))
			}
			link, serr := svc.CreateShare(cmd.Context(), filename, shareOpts...)
			if serr != nil {
				ios.WriteErrLine("创建分享链接失败: %v", serr)
				return fmt.Errorf("创建分享链接失败: %w", serr)
			}

			serverURL, _ := cmd.Flags().GetString("server")
			shareURL := strings.TrimRight(serverURL, "/") + "/s/" + link.Token

			fm := buildFormatterWithWriter(ios.Out, cmd)
			fm.PrintShareCreated(link, shareURL)
			return nil
		},
	}
	cmd.Flags().String("ttl", "24h", "有效期（例如 1h, 24h, 168h, 720h，不支持 d 天）")
	cmd.Flags().Int("max-downloads", 0, "最大下载次数（0=不限）")
	cmd.Flags().Bool("one-time", false, "一次性分享（下载一次后自动失效）")
	return cmd
}

// resolveShareCreateFilename 把用户位置参数解析为**卷内相对路径**（服务端 ValidateFilePath
// 拒绝前导 `/`）。卷 URI `vault:/docs/x.txt` 经 applyVolumeContext 后为 `/docs/x.txt` ⇒
// ResolveRemotePath 去 `/` 得 `docs/x.txt`（忽略 cwd）；普通相对路径拼 `cd` 当前目录
// （与 delete/download/meta 同一解析）。st 为 nil（测试/无状态）时只去前导 `/`。
func resolveShareCreateFilename(st *state.State, arg string) (string, error) {
	if st == nil {
		return strings.TrimPrefix(arg, "/"), nil
	}
	return st.ResolveRemotePath(arg)
}

// shareCreateOptions 从 flag 解析分享选项（ttl/max-downloads/one-time）。
//
// 显式非法值必须报错（不能静默回落默认）：`--ttl 7d`/拼写错误/`--ttl 0` 曾悄悄变 24h；
// `--max-downloads -1` 曾因 `>0` 判断静默变 0（= 不限），与服务端 #2603 拒绝负数不一致。
func shareCreateOptions(cmd *cobra.Command) ([]client.ShareOption, error) {
	ttl := 24 * time.Hour
	if ttlStr, _ := cmd.Flags().GetString("ttl"); ttlStr != "" {
		d, parseErr := time.ParseDuration(ttlStr)
		if parseErr != nil || d <= 0 {
			return nil, fmt.Errorf("无效的 --ttl %q（支持 Go duration：1h / 24h / 168h；不支持 d 天）", ttlStr)
		}
		ttl = d
	}
	maxDownloads, _ := cmd.Flags().GetInt("max-downloads")
	if maxDownloads < 0 {
		return nil, fmt.Errorf("--max-downloads 不能为负数（收到 %d；0 = 不限）", maxDownloads)
	}
	oneTime, _ := cmd.Flags().GetBool("one-time")

	var shareOpts []client.ShareOption
	if ttl > 0 {
		shareOpts = append(shareOpts, client.WithShareTTL(ttl))
	}
	if oneTime {
		shareOpts = append(shareOpts, client.WithShareOneTime())
	}
	if maxDownloads > 0 {
		shareOpts = append(shareOpts, client.WithShareMaxDownloads(maxDownloads))
	}
	return shareOpts, nil
}

// NewCmdShareList 创建 share list 命令的工厂函数。
func NewCmdShareList(factory clientfactory.Factory, ios cli.IOStreams) *cobra.Command {
	return &cobra.Command{SilenceUsage: true, SilenceErrors: true,
		Use:   "list",
		Short: "列出所有分享链接",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			svc, err := factory.NewClient(cmd)
			if err != nil {
				return err
			}

			shares, err := svc.ListShares(cmd.Context())
			if err != nil {
				ios.WriteErrLine("获取分享列表失败: %v", err)
				return fmt.Errorf("获取分享列表失败: %w", err)
			}

			fm := buildFormatterWithWriter(ios.Out, cmd)
			fm.PrintShareList(shares)
			return nil
		},
	}
}

// NewCmdShareRevoke 创建 share revoke 命令的工厂函数。
func NewCmdShareRevoke(factory clientfactory.Factory, ios cli.IOStreams) *cobra.Command {
	return &cobra.Command{SilenceUsage: true, SilenceErrors: true,
		Use:   "revoke <token>",
		Short: "撤销分享链接",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			svc, err := factory.NewClient(cmd)
			if err != nil {
				return err
			}

			if err := svc.RevokeShare(cmd.Context(), args[0]); err != nil {
				ios.WriteErrLine("撤销分享链接失败: %v", err)
				return fmt.Errorf("撤销分享链接失败: %w", err)
			}

			fm := buildFormatterWithWriter(ios.Out, cmd)
			fm.PrintShareRevoked(args[0])
			return nil
		},
	}
}
