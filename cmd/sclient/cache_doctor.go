// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// cache_doctor.go 实现 `sclient cache doctor <pool>`：缓存盘**物理事实自检**（只读）。
//
// 为什么需要（2026-12-03）：删除/淘汰/失效会清空父目录，历史残留由启动重建回收，但运维
// 此前只能手工 `find <盘根> -type f | wc -l`、`find -type d -empty | wc -l`，再与
// `cache entries` 里的 total 心算比对。本命令把这三件事一次做完并给出结论。
//
// 只读：不删、不修、不登记。`orphan_files` 非 0 时**不要**据此自动删除——可能是历史遗留
// （旧布局迁移失败 / 重建跳过的非法名 / staging 残留），需结合重建日志判断。

import (
	"encoding/json"
	"fmt"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/units/sizex"
	"github.com/spf13/cobra"
)

// cacheDoctorDisk 是单盘统计（与 `pkg/volume/cache.FSStat` 的 JSON 字段同名）。
type cacheDoctorDisk struct {
	Index           int    `json:"index"`
	Root            string `json:"root"`
	Entries         int    `json:"entries"`
	Files           int    `json:"files"`
	Dirs            int    `json:"dirs"`
	EmptyDirs       int    `json:"empty_dirs"`
	AnchorEmptyDirs int    `json:"anchor_empty_dirs"`
	// PrunedDirs 只出现在 summary（本进程累计自动清理的空目录数）。
	PrunedDirs   int64 `json:"pruned_dirs"`
	StagingFiles int   `json:"staging_files"`
	OrphanFiles  int   `json:"orphan_files"`
	// MissingFiles 是「账本有条目但盘上没有文件」的数量（缓存被外部删除/盘部分损坏）。
	MissingFiles int `json:"missing_files"`
	// Bytes 是盘上普通文件总字节（含 staging）；与 `cache pools` 的 used 对比可发现记账漂移。
	Bytes      int64 `json:"bytes"`
	WalkErrors int   `json:"walk_errors"`
}

// cacheDoctorResp 是 `/api/cache/pools/{name}/fs-stat` 的响应。
type cacheDoctorResp struct {
	Pool string `json:"pool"`
	// Disabled/Reason 在池被禁用（配置存在但装配失败）时由服务端 409 响应带回。
	Disabled bool              `json:"disabled"`
	Reason   string            `json:"reason"`
	Disks    []cacheDoctorDisk `json:"disks"`
	Summary  cacheDoctorDisk   `json:"summary"`
}

func newCmdCacheDoctor(factory clientfactory.Factory, ios cli.IOStreams) *cobra.Command {
	var jsonOut bool
	cmd := &cobra.Command{
		Use:           "doctor <pool>",
		Short:         "缓存盘物理事实自检（只读：盘上文件/目录/空目录 vs 状态库条目数）",
		SilenceUsage:  true,
		SilenceErrors: true,
		Long: `缓存盘物理事实自检（只读，不删不修）。

对比「盘上真实文件数」与「状态库条目数」，并统计空目录与 staging 残留：
- empty_dirs：收敛后应只剩结构锚点（<卷名>/、.sproxy-*/<卷名>/），明显偏多说明清理没生效；
- orphan_files：盘上多余的普通文件（历史遗留/旧布局迁移失败/staging 残留），
  **不要据此自动删除**，结合 ` + "`cache entries`" + ` 与重建日志（skipped_unparsed/skipped_invalid）判断。

使用示例:
  sclient cache doctor mydisk-cipher
  sclient cache doctor mydisk-cipher --json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			svc, err := factory.NewClient(cmd)
			if err != nil {
				return fmt.Errorf(errFmtInitClient, err)
			}
			path := fmt.Sprintf("/api/cache/pools/%s/fs-stat", args[0])
			var resp cacheDoctorResp
			if derr := svc.DoJSON(cmd.Context(), "GET", path, nil, &resp); derr != nil {
				// 409 = 池已禁用（配置存在但装配失败）：直接给出原因，别让人以为「池名写错」。
				if resp.Disabled {
					ios.WriteErrLine("该缓存池已禁用（配置存在但装配失败）：%s", resp.Reason)
					return derr
				}
				ios.WriteErrLine("缓存盘自检失败: %v", derr)
				return derr
			}
			if jsonOut {
				return json.NewEncoder(ios.Out).Encode(resp)
			}
			for _, line := range renderCacheDoctor(resp) {
				ios.WriteOutLine("%s", line)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&jsonOut, "json", false, "输出原始 JSON")
	return cmd
}

// renderCacheDoctor 把自检结果渲染成结论优先的文本（第一行就是判断，细节在下面）。
// renderCacheDoctor 渲染自检结果（结论优先）。
func renderCacheDoctor(resp cacheDoctorResp) []string {
	s := resp.Summary
	out := []string{
		fmt.Sprintf("池 %s：盘上 %d 个普通文件 / %d 个目录（其中空目录 %d）· 状态库条目 %d",
			resp.Pool, s.Files, s.Dirs, s.EmptyDirs, s.Entries),
	}
	// 结论：先说「是否干净」，再说细节。
	//
	// **必须区分「结构锚点空目录」与「真残留」**：锚点（`<卷名>/`、`.sproxy-*/<卷名>/`）是
	// 设计上永不删除的结构，把它们算成「残留、重启会回收」会误导运维反复重启（生产实测：
	// 收敛后仍报 2 个空目录，两个都是锚点）。
	residualDirs := s.EmptyDirs - s.AnchorEmptyDirs
	// `walk_errors > 0` ⇒ 有子树不可读，files/dirs/empty_dirs 都只是**下界**：
	// 「文件数 == 条目数」可能只是巧合（不可读子树里恰好没有文件，也可能有一堆）。
	// 此时**不给干净/残留结论**，否则运维会把「统计不可信」当成「盘上没问题」。
	if s.WalkErrors > 0 {
		out = append(out, fmt.Sprintf("结论：统计不完整（%d 个子目录不可读，下面的比较只是下界，勿作定论）；"+
			"可先 `cache doctor --json` 看具体盘，或检查盘根权限/挂载", s.WalkErrors))
		if s.PrunedDirs > 0 {
			out = append(out, fmt.Sprintf("本进程累计自动清理空目录 %d 个（删除条目后立即执行，无需重启）",
				s.PrunedDirs))
		}
		return appendDiskDetailLines(out, resp.Disks)
	}
	switch {
	case s.Files == s.Entries && residualDirs <= 0 && s.StagingFiles == 0:
		if s.AnchorEmptyDirs == 0 {
			out = append(out, "结论：干净（文件数 == 条目数，无空目录、无 staging 残留）")
		} else {
			out = append(out, fmt.Sprintf("结论：干净（文件数 == 条目数；仅有 %d 个**结构锚点**空目录，"+
				"设计上保留、无需处理）", s.AnchorEmptyDirs))
		}
	case s.Files == s.Entries:
		out = append(out, fmt.Sprintf("结论：文件与条目一致；仍有 %d 个空目录 / %d 个 staging 残留"+
			"（重启一次或等待下一轮重建会自动回收）", residualDirs, s.StagingFiles))
	case s.MissingFiles > 0:
		// 账本有条目、盘上没有文件（旧实现只说「多 -N 个」，文案与事实相反）。
		out = append(out, fmt.Sprintf("结论：盘上比**账本少** %d 个文件（记录在、物理文件不在）；"+
			"读取时会 miss 回源并自愈，持续出现请查盘（外部删除/盘部分损坏）", s.MissingFiles))
	default:
		out = append(out, fmt.Sprintf("结论：盘上比状态库多 %d 个普通文件（见下明细；"+
			"**不要**据此自动删除，先结合 cache entries 与重建日志判断）", s.OrphanFiles))
	}
	// 「删除即检查」是自动行为：把本进程累计清理数显式打出来，运维删完缓存可直接对照。
	if s.PrunedDirs > 0 {
		out = append(out, fmt.Sprintf("本进程累计自动清理空目录 %d 个（删除条目后立即执行，无需重启）",
			s.PrunedDirs))
	}
	return appendDiskDetailLines(out, resp.Disks)
}

// appendDiskDetailLines 渲染每盘明细 + 不可读子目录告警（两条结论路径共用，避免重复实现）。
func appendDiskDetailLines(out []string, disks []cacheDoctorDisk) []string {
	for _, d := range disks {
		line := fmt.Sprintf("  disk#%d %s：文件 %d（%s）/ 条目 %d / 目录 %d（空 %d，其中锚点 %d）/ staging %d / 孤儿 %d",
			d.Index, orDash(d.Root), d.Files, sizex.FormatHuman(d.Bytes), d.Entries, d.Dirs,
			d.EmptyDirs, d.AnchorEmptyDirs, d.StagingFiles, d.OrphanFiles)
		if d.MissingFiles > 0 {
			line += fmt.Sprintf(" / 缺失 %d", d.MissingFiles)
		}
		out = append(out, line)
		if d.WalkErrors > 0 {
			out = append(out, fmt.Sprintf("    警告：%d 个子目录不可读，统计不完整", d.WalkErrors))
		}
	}
	return out
}
