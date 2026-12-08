// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// cache_purge.go 实现 `sclient cache purge`（隐藏运维命令）：按卷/路径前缀清空缓存。
//
// 为什么需要：UI 的「清空」在卷详情抽屉里，生产机上批量清理（例如清掉某目录下的陈旧窗口条目）
// 只能靠手写签名 curl。本命令走 `FileClient.DoJSON`，与 `cache files/grid` 同一套链路。
//
// 安全语义与服务端一致（**不新增任何放行**）：
//   - 默认**拒绝**丢弃 `awaiting_upload`（尚未补传远端的唯一副本）⇒ 服务端 409 且回 pending 数；
//   - 只有显式 `--force` 才连同 awaiting_upload 一起清（二次确认由调用方负责，命令只做清晰提示）。

import (
	"encoding/json"
	"fmt"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/units/sizex"
	"github.com/spf13/cobra"
)

// cachePurgeReq 是清空请求体（与服务端 `cachePurgeRequest` 同构）。
type cachePurgeReq struct {
	Volume string `json:"volume"`
	Path   string `json:"path,omitempty"`
	Force  bool   `json:"force,omitempty"`
}

// cachePurgeResp 是清空响应（与服务端 `cachePurgeResponse` 同构）。
type cachePurgeResp struct {
	Success bool   `json:"success"`
	Removed int    `json:"removed"`
	Bytes   int64  `json:"bytes"`
	Pending int    `json:"pending"`
	Warning string `json:"warning,omitempty"`
	Message string `json:"message,omitempty"`
}

// newCmdCachePurge 创建 `cache purge <volume>`。
func newCmdCachePurge(factory clientfactory.Factory, ios cli.IOStreams) *cobra.Command {
	var (
		prefix  string
		force   bool
		yes     bool
		jsonOut bool
	)
	cmd := &cobra.Command{
		SilenceUsage:  true,
		SilenceErrors: true,
		Use:           "purge <volume>",
		Short:         "清空某卷的本地缓存（可选路径前缀；默认拒绝丢弃待补传副本）",
		Long: `清空远程卷的本地缓存（只删本地副本，远端数据不受影响）。

默认拒绝丢弃 awaiting_upload 条目（尚未补传远端的唯一副本）：服务端返回 409 与该条数。
确认远端已有正确内容后，可加 --force 连同它们一起丢弃（不可恢复）。

必须显式给 --yes 才会执行（避免误敲）。

使用示例:
  sclient cache purge baidu --yes                     # 清空整卷
  sclient cache purge baidu --path jav/a --yes         # 只清某前缀
  sclient cache purge baidu --yes --force             # 连待补传副本一起丢弃（不可恢复）`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			volume := args[0]
			if !yes {
				ios.WriteErrLine("未执行：清空缓存会删除本地副本（远端不受影响）。确认请加 --yes（丢弃待补传副本需 --force）")
				return fmt.Errorf("缺少 --yes")
			}
			svc, err := factory.NewClient(cmd)
			if err != nil {
				ios.WriteErrLine(errFmtInitClientPrint, err)
				return fmt.Errorf(errFmtInitClient, err)
			}
			req := cachePurgeReq{Volume: volume, Path: trimSlash(prefix), Force: force}
			var resp cachePurgeResp
			der := svc.DoJSON(cmd.Context(), "POST", "/api/cache/purge", req, &resp)
			if jsonOut {
				_ = json.NewEncoder(ios.Out).Encode(resp)
			}
			if der != nil {
				// 409 = 存在 awaiting_upload（服务端不变更状态）：把 pending 数讲清楚，提示 --force。
				if resp.Pending > 0 {
					ios.WriteErrLine("未执行：该卷有 %d 条待补传副本（awaiting_upload）。确认远端内容正确后加 --force 丢弃", resp.Pending)
					return der
				}
				ios.WriteErrLine("清空缓存失败: %v", der)
				return der
			}
			if !jsonOut {
				writeCachePurgeResult(ios, volume, req, resp)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&prefix, "path", "", "只清空该路径前缀下的条目（空=整卷）")
	cmd.Flags().BoolVar(&force, "force", false, "连 awaiting_upload（待补传的唯一副本）一起丢弃（不可恢复）")
	cmd.Flags().BoolVar(&yes, "yes", false, "确认执行（必须显式给出）")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "输出原始 JSON")
	return cmd
}

// writeCachePurgeResult 打印结果（成功 + 残留告警 + force 提示）。
func writeCachePurgeResult(ios cli.IOStreams, volume string, req cachePurgeReq, resp cachePurgeResp) {
	scope := "整卷"
	if req.Path != "" {
		scope = "前缀 " + req.Path
	}
	ios.WriteOutLine("已清空 %s 的本地缓存（%s）：%d 条 · %s", volume, scope, resp.Removed, sizex.FormatHuman(resp.Bytes))
	if resp.Warning != "" {
		ios.WriteWarnLine("注意：部分缓存文件未能物理删除（%s）——记录已摘除，残留由下次启动重建收敛", resp.Warning)
	}
	if req.Force {
		ios.WriteWarnLine("已按 --force 丢弃 awaiting_upload 副本（不可恢复）")
	}
}

// trimSlash 去掉首尾斜杠（服务端按「去掉斜杠的前缀」匹配，空串=整卷）。
func trimSlash(s string) string {
	for len(s) > 0 && s[0] == '/' {
		s = s[1:]
	}
	for len(s) > 0 && s[len(s)-1] == '/' {
		s = s[:len(s)-1]
	}
	return s
}
