// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// volume_reclaim_stray.go：`sclient volume reclaim-stray`（回收索引外 meta，2026-12-08）。
//
// 场景：元数据审计报 `stray_metas>0`（索引里没有归属的存活 meta，历史残留/索引漏登记）。
// 这类 meta 不被任何活文件引用，但 GC 会**保护**它（当活引用）、`volume orphans` 也只管孤儿块
// ⇒ 只能人工清理。本命令把「先备份、再删 meta、最后删无引用块」做成一条可审计的操作。
//
// 安全默认：**dry-run 默认开启**；写必须显式 `--dry-run=false` 且给 `--backup-dir`。

import (
	"encoding/json"
	"fmt"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/spf13/cobra"
)

// NewCmdVolumeReclaimStray 创建 `volume reclaim-stray` 命令。
func NewCmdVolumeReclaimStray(factory clientfactory.Factory, ios cli.IOStreams) *cobra.Command {
	var (
		volume    string
		backupDir string
		dryRun    bool
		jsonOut   bool
	)
	cmd := &cobra.Command{SilenceUsage: true, SilenceErrors: true,
		Use:   "reclaim-stray --volume <卷>",
		Short: "回收「索引外」的存活 meta（先备份、再删 meta 与其无引用分块）",
		Long: `回收元数据审计里 stray_metas 指出的**索引外存活 meta**。

判定（服务端逐条 fail-closed）：
  - 索引必须非空（否则「不在索引」无法区分残留与未扫描）；
  - meta 名不在索引任何条目里；
  - 整文件 sha256 **不与任何索引文件相同**（相同 ⇒ 更可能是索引漏登记，跳过并在 skipped 里说明）。

顺序：**先备份 meta blob → 删 meta → 删其无任何活引用的分块**（中断最坏只留孤儿块，可被 GC 清）。

安全默认：dry-run 默认开启；写必须显式 --dry-run=false 且必须给 --backup-dir。`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runReclaimStray(cmd, ios, factory, reclaimOpts{volume: volume, backupDir: backupDir, dryRun: dryRun, json: jsonOut})
		},
	}
	cmd.Flags().StringVar(&volume, "volume", "", "卷名（必填）")
	cmd.Flags().StringVar(&backupDir, "backup-dir", "", "meta 备份目录（写模式**必填**）")
	cmd.Flags().BoolVar(&dryRun, "dry-run", true, "只出清单（默认 true；写须显式 --dry-run=false）")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "输出原始 JSON")
	return cmd
}

// reclaimOpts 是 reclaim-stray 的参数集合（S107：参数收敛）。
type reclaimOpts struct {
	volume    string
	backupDir string
	dryRun    bool
	json      bool
}

// runReclaimStray 是命令执行体（拆出以控认知复杂度）。
func runReclaimStray(cmd *cobra.Command, ios cli.IOStreams, factory clientfactory.Factory, o reclaimOpts) error {
	if o.volume == "" {
		return fmt.Errorf("必须指定 --volume")
	}
	if !o.dryRun && o.backupDir == "" {
		return fmt.Errorf("写模式必须给 --backup-dir（回收前先备份 meta blob）")
	}
	c, err := factory.NewClient(cmd)
	if err != nil {
		return err
	}
	rep, rerr := c.ReclaimStrayMetas(cmd.Context(), o.volume, o.backupDir, o.dryRun)
	if rerr != nil {
		return rerr
	}
	if o.json {
		b, _ := json.MarshalIndent(rep, "", "  ")
		ios.WriteOutLine("%s", string(b))
		return nil
	}
	mode := "APPLY"
	if rep.DryRun {
		mode = "dry-run"
	}
	ios.WriteOutLine("卷 %s  模式 %s  候选 %d  已回收 %d  分块 %d  释放 %d 字节",
		o.volume, mode, rep.Candidates, rep.Reclaimed, rep.ChunksDeleted, rep.BytesFreed)
	for _, it := range rep.Items {
		ios.WriteOutLine("  %s", it)
	}
	for _, sk := range rep.Skipped {
		ios.WriteErrLine("  跳过: %s", sk)
	}
	return nil
}
