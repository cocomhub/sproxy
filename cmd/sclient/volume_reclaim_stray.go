// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// volume_reclaim_stray.go：`sclient volume reclaim-stray` / `reclaim-orphans`（回收索引外 meta /
// 无引用孤儿块，2026-12-08）。
//
// reclaim-stray：元数据审计报 `stray_metas>0`（索引里没有归属的存活 meta）。这类 meta 不被任何
// 活文件引用，但 GC 会**保护**它（当活引用）、`volume orphans` 也只管孤儿块 ⇒ 只能显式清理。
// reclaim-orphans：`volume orphans` 列出的块（无任何 meta 引用）；此前只能看不能删（删要 GC）。
//
// 安全默认：两条命令都 **dry-run 默认开启**；写必须显式 `--dry-run=false` 且给 `--backup-dir`。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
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
  - 整文件 sha256 命中某个索引文件 ⇒ 判为**冗余 meta**（数据由活文件承载）；
    未命中 ⇒ 真残留（无主）。两类都按「是否被活引用」处理分块：被引用则保留，否则回收。

顺序：**先备份 meta blob → 删 meta → 删其无任何活引用的分块**。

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

// NewCmdVolumeReclaimOrphans 创建 `volume reclaim-orphans` 命令（回收无任何 meta 引用的分块）。
func NewCmdVolumeReclaimOrphans(factory clientfactory.Factory, ios cli.IOStreams) *cobra.Command {
	var (
		volume    string
		backupDir string
		dryRun    bool
		jsonOut   bool
	)
	cmd := &cobra.Command{SilenceUsage: true, SilenceErrors: true,
		Use:   "reclaim-orphans --volume <卷>",
		Short: "回收「无任何 meta 引用」的分块（先落盘清单，再删）",
		Long: `回收 volume orphans 列出的**孤儿块**（没有任何 meta 引用它们）。

判据完全复用只读孤儿审计（fail-closed）：引用集合 = 索引 + 逐容器重读全部 file meta，
池引用单独保护；引用集合不可信 ⇒ 拒绝出清单，更拒绝删。

安全默认：dry-run 默认开启；写必须显式 --dry-run=false 且给 --backup-dir ——
删除前把清单（容器/名字/owner/时间）落盘为唯一可追溯物（孤儿块内容本身无备份意义）。`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runReclaimOrphans(cmd, ios, factory, reclaimOpts{volume: volume, backupDir: backupDir, dryRun: dryRun, json: jsonOut})
		},
	}
	cmd.Flags().StringVar(&volume, "volume", "", "卷名（必填）")
	cmd.Flags().StringVar(&backupDir, "backup-dir", "", "清单落盘目录（写模式**必填**）")
	cmd.Flags().BoolVar(&dryRun, "dry-run", true, "只出清单（默认 true；写须显式 --dry-run=false）")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "输出原始 JSON")
	return cmd
}

// NewCmdVolumeGC 创建 `volume gc` 命令（显式触发一次卷内 GC）。
func NewCmdVolumeGC(factory clientfactory.Factory, ios cli.IOStreams) *cobra.Command {
	var (
		volume  string
		jsonOut bool
	)
	cmd := &cobra.Command{SilenceUsage: true, SilenceErrors: true,
		Use:   "gc --volume <卷>",
		Short: "显式触发一次卷内 GC（墓碑 meta + 孤儿块）",
		Long: `显式触发一次卷内 GC。

与 reclaim-orphans 的分工：reclaim-orphans 只删「无任何 meta 引用的块」并落盘清单（可 dry-run）；
GC 是维护工具，还会收尾**墓碑 meta**（Deleted=true）与池引用生命周期。

注意：GC 在真实远端卷上是重操作（墓碑重确认要解密 meta）。`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if volume == "" {
				return fmt.Errorf("必须指定 --volume")
			}
			c, err := factory.NewClient(cmd)
			if err != nil {
				return err
			}
			return pollVolumeGC(cmd, ios, c, volume, jsonOut)
		},
	}
	cmd.Flags().StringVar(&volume, "volume", "", "卷名（必填）")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "输出原始 JSON")
	return cmd
}

// pollVolumeGC 触发并**等待**卷 GC（服务端异步：202 running ⇒ 轮询到 done/failed）。
//
// 为什么必须轮询（真机 2026-12-09）：1091 容器一次 GC 实测 5m0.0s，同步请求会撞客户端 300s
// 超时 —— 用户看到失败、服务端其实刚返回 200（重试还可能重复执行）。
func pollVolumeGC(cmd *cobra.Command, ios cli.IOStreams, c *client.FileClient, volume string, jsonOut bool) error {
	ctx := cmd.Context()
	st, err := c.TriggerVolumeGC(ctx, volume, true)
	if err != nil {
		return err
	}
	var printer jobStatePrinter
	report := func() {
		body, _ := json.Marshal(map[string]any{"state": st.State, "started_at": st.StartedAt})
		if txt, ok := printer.Next(body, gcStatusCode(st.State)); ok {
			ios.WriteOutLine("%s", txt)
		}
	}
	report()
	for st.State == "running" {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
		}
		if st, err = c.TriggerVolumeGC(ctx, volume, false); err != nil {
			return err
		}
		report()
	}
	if st.State == "failed" {
		return fmt.Errorf("卷 %s GC 失败（见服务端日志）", volume)
	}
	if jsonOut {
		b, _ := json.MarshalIndent(st, "", "  ")
		ios.WriteOutLine("%s", string(b))
		return nil
	}
	ios.WriteOutLine("卷 %s  GC 完成：删除 %d 个条目", volume, st.Deleted)
	return nil
}

// awaitReclaimState 触发异步回收并轮询到终态（唯一实现：两个 reclaim 命令共用）。
//
// state 是「从响应取状态字符串」的投影函数（Go 不允许在包外给 client 类型加方法）。
func awaitReclaimState[T any](ctx context.Context, volume, action string,
	state func(T) string, trigger func(context.Context) (T, error),
	poll func(context.Context) (T, error)) (T, error) {
	var zero T
	st, err := trigger(ctx)
	if err != nil {
		return zero, err
	}
	for state(st) == "running" {
		select {
		case <-ctx.Done():
			return zero, ctx.Err()
		case <-time.After(3 * time.Second):
		}
		if st, err = poll(ctx); err != nil {
			return zero, err
		}
	}
	if state(st) == "failed" {
		return zero, fmt.Errorf("卷 %s %s 失败（见服务端日志）", volume, action)
	}
	return st, nil
}

// gcStatusCode 把异步状态映射成 HTTP 语义（供 jobStatePrinter 判定"终态必须打印"）。
func gcStatusCode(state string) int {
	switch state {
	case "running":
		return http.StatusAccepted
	case "failed":
		return http.StatusServiceUnavailable
	default:
		return http.StatusOK
	}
}

// reclaimOpts 是两条回收命令的参数集合（S107：参数收敛）。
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
	st, err := awaitReclaimState(cmd.Context(), o.volume, "回收索引外 meta",
		func(s client.StrayReclaimState) string { return s.State },
		func(ctx context.Context) (client.StrayReclaimState, error) {
			return c.TriggerReclaimStrayMetas(ctx, o.volume, o.backupDir, o.dryRun, true)
		},
		func(ctx context.Context) (client.StrayReclaimState, error) {
			return c.TriggerReclaimStrayMetas(ctx, o.volume, o.backupDir, o.dryRun, false)
		})
	if err != nil {
		return err
	}
	rep := st.Report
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

// runReclaimOrphans 是 reclaim-orphans 的执行体。
func runReclaimOrphans(cmd *cobra.Command, ios cli.IOStreams, factory clientfactory.Factory, o reclaimOpts) error {
	if o.volume == "" {
		return fmt.Errorf("必须指定 --volume")
	}
	if !o.dryRun && o.backupDir == "" {
		return fmt.Errorf("写模式必须给 --backup-dir（删除前必须先落盘清单）")
	}
	c, err := factory.NewClient(cmd)
	if err != nil {
		return err
	}
	st, err := awaitReclaimState(cmd.Context(), o.volume, "回收孤儿块",
		func(s client.OrphanReclaimState) string { return s.State },
		func(ctx context.Context) (client.OrphanReclaimState, error) {
			return c.TriggerReclaimOrphanChunks(ctx, o.volume, o.backupDir, o.dryRun, true)
		},
		func(ctx context.Context) (client.OrphanReclaimState, error) {
			return c.TriggerReclaimOrphanChunks(ctx, o.volume, o.backupDir, o.dryRun, false)
		})
	if err != nil {
		return err
	}
	rep := st.Report
	if o.json {
		b, _ := json.MarshalIndent(rep, "", "  ")
		ios.WriteOutLine("%s", string(b))
		return nil
	}
	mode := "APPLY"
	if rep.DryRun {
		mode = "dry-run"
	}
	ios.WriteOutLine("卷 %s  模式 %s  候选 %d  已回收 %d", o.volume, mode, rep.Candidates, rep.Reclaimed)
	for _, it := range rep.Items {
		ios.WriteOutLine("  %s", it)
	}
	if rep.Manifest != "" {
		ios.WriteOutLine("  清单: %s", rep.Manifest)
	}
	for _, sk := range rep.Skipped {
		ios.WriteErrLine("  跳过: %s", sk)
	}
	return nil
}
