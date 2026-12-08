// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// volume_repair_chunks.go：`sclient volume repair-chunks`（只修缺失分块，2026-12-04）。
//
// 用途：某文件缺 1 个数据分块（读取在该区间失败）时，**只重新下载/上传这一块**：
// 服务端从 `--source` 源文件读该块区间 → 重算同名同字节密文（收敛档）→ 只上传这些块。
//
// 安全默认：**dry-run 默认开启**（只报告缺哪些块）；写必须显式 `--dry-run=false` 且给
// `--backup-dir`（服务端会先把 meta blob + 分块计划 + 容器清单备份到该目录，备份失败即中止）。

import (
	"encoding/json"
	"fmt"
	"runtime"
	"strings"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
	"github.com/spf13/cobra"
)

// NewCmdVolumeRepairChunks 创建 `volume repair-chunks` 命令。
func NewCmdVolumeRepairChunks(factory clientfactory.Factory, ios cli.IOStreams) *cobra.Command {
	var (
		volume     string
		source     string
		sourceURL  string
		fromParity bool
		fromCopy   bool
		backupDir  string
		dryRun     bool
		jsonOut    bool
	)
	cmd := &cobra.Command{SilenceUsage: true, SilenceErrors: true,
		Use:   "repair-chunks <卷>:<路径>",
		Short: "只修复缺失的数据分块（先备份 meta，再只上传缺失块）",
		Long: `只修复**缺失的数据分块**（其它分块零传输、meta 不改）。

背景：文件缺 1 个分块时，全量重传要传整个文件。收敛档（AlgoV2GCM）下每块的密文与名字
都由 (卷密钥, 整文件 CID, 块序号) 确定性派生 ⇒ 拿到**该块明文**（源文件对应区间）即可重算出
同名同字节密文，只上传这一块。

安全约束（写死）：
  - **默认 dry-run**（只列出缺哪些块）；
  - 写必须显式 --dry-run=false，且必须给 --backup-dir：服务端会先把 **meta blob（密文原样）
    + 分块计划 + 容器当前清单** 备份到该目录，**备份失败即中止**（原始数据绝不冒险）；
  - --source 源文件**只读**（只读取缺失块的区间），大小必须与 meta 记录一致；
  - 卷启用 erasure 时可用 --from-parity：**无需任何外部源**，由 parity ^ 其余分块复原并写回；
  - 本地没有原件时可用 --source-url <https 直链>：服务端只按区间拉取缺失块覆盖的范围，
    且必须满足「服务端 repair_source_allow_hosts 白名单 + 支持 Range + 长度与 meta 一致」；
  - 卷内还有同内容副本（同 sha256）时可用 --from-copy（**零外部依赖**）：服务端从副本读缺失块
    的明文区间再重算写回；未给任何源时也会**自动**先试这条路。`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runRepairChunks(cmd, args, ios, factory, repairOpts{volume: volume, source: source, sourceURL: sourceURL,
				fromParity: fromParity, fromCopy: fromCopy, backupDir: backupDir, dryRun: dryRun, jsonOut: jsonOut})
		},
	}
	cmd.Flags().StringVar(&volume, "volume", "", "卷名（也可用 <卷>:<路径> 形式）")
	cmd.Flags().StringVar(&source, "source", "", "本机源文件路径（只读，大小须与 meta 一致）")
	cmd.Flags().StringVar(&sourceURL, "source-url", "", "远端直链（https；服务端须白名单该主机且须支持 Range）")
	cmd.Flags().BoolVar(&fromParity, "from-parity", false, "从 erasure parity 自愈（无需外部源；卷须启用 erasure）")
	cmd.Flags().BoolVar(&fromCopy, "from-copy", false, "用卷内同内容副本作为源（无需外部源；未给 source/source-url 时也会自动尝试）")
	cmd.Flags().StringVar(&backupDir, "backup-dir", "", "修复前备份目录（写模式**必填**）")
	cmd.Flags().BoolVar(&dryRun, "dry-run", true, "只报告计划（默认 true；写须显式 --dry-run=false）")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "输出原始 JSON")
	return cmd
}

// repairOpts 是 repair-chunks 的参数集合（S107：参数过多收敛为结构体）。
type repairOpts struct {
	volume     string
	source     string
	sourceURL  string
	fromParity bool
	fromCopy   bool
	backupDir  string
	dryRun     bool
	jsonOut    bool
}

// runRepairChunks 是命令执行体（拆出以控认知复杂度）。
func runRepairChunks(cmd *cobra.Command, args []string, ios cli.IOStreams,
	factory clientfactory.Factory, o repairOpts) error {
	vol, rel, ok := parseVolumePathArg(args[0])
	if !ok || rel == "" || rel == "/" {
		return fmt.Errorf("参数应为 <卷>:<路径>（如 baidu:jav/a/x.mp4 或 baidu:/jav/a/x.mp4）：%q", args[0])
	}
	if o.volume != "" {
		vol = o.volume
	}
	if vol == "" {
		return fmt.Errorf("必须指定卷名（<卷>:<路径> 或 --volume）")
	}
	c, err := factory.NewClient(cmd)
	if err != nil {
		return err
	}
	rep, rerr := c.RepairChunks(cmd.Context(), vol, client.ChunkRepairRequest{
		Path: rel, Source: o.source, SourceURL: o.sourceURL, FromParity: o.fromParity,
		FromVolumeCopy: o.fromCopy, BackupDir: o.backupDir, DryRun: o.dryRun,
	})
	if rerr != nil {
		return rerr
	}
	if o.jsonOut {
		body, _ := json.MarshalIndent(rep, "", "  ")
		ios.WriteOutLine("%s", string(body))
		return nil
	}
	mode := "APPLY"
	if rep.DryRun {
		mode = "dry-run"
	}
	ios.WriteOutLine("卷 %s  文件 %s  模式 %s", vol, rep.Rel, mode)
	ios.WriteOutLine("  缺失分块: %v", rep.Missing)
	if !rep.DryRun {
		ios.WriteOutLine("  已修复:   %v", rep.Repaired)
		ios.WriteOutLine("  仍缺失:   %v", rep.StillMissing)
		if rep.BackupDir != "" {
			ios.WriteOutLine("  备份目录: %s（meta.blob.bak + manifest.json）", rep.BackupDir)
		}
	}
	if len(rep.StillMissing) > 0 {
		return fmt.Errorf("仍有 %d 个分块未修复（见 still_missing）", len(rep.StillMissing))
	}
	return nil
}

// parseVolumePathArg 解析 `<卷>:<路径>`（兼容 `baidu:jav/...` 与 `baidu:/jav/...` 两种写法）。
//
// 为什么放宽：仓库既有 splitVolumeURI 要求 `:/`（避免误判 Windows 盘符 `C:/x`），
// 但运维直觉常写 `baidu:jav/...` ⇒ 本命令在 **非盘符** 前提下补一个斜杠再交给 splitVolumeURI。
func parseVolumePathArg(arg string) (vol, rel string, ok bool) {
	if v, r, ok := splitVolumeURI(arg); ok {
		return v, r, true
	}
	if idx := strings.Index(arg, ":"); idx > 0 && !isWindowsDrivePath(arg, runtime.GOOS == "windows") {
		return splitVolumeURI(arg[:idx] + ":/" + strings.TrimPrefix(arg[idx+1:], "/"))
	}
	return "", "", false
}
