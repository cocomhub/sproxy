// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// cache.go 实现 `sclient cache`（**隐藏**运维命令族）：缓存池巡检与「按原始文件」视图。
//
// 为什么需要 CLI（2026-12-01 生产核查驱动）：
// 缓存视图的「是否按原始文件聚合」只有两个判据——`/api/cache/pools/{name}/files` 的行里
// `logical_volume` 是否 != `volume`（= 解析器已装配），以及 `unresolved` 是否非 0。此前只能靠
// 打开 Web UI 或用 curl 手写 SproxySig 签名；一条命令即可在生产机上**直接核对**，避免
// 「部署了但没生效」只能靠界面猜。
//
// 设计约束：
//   - **Hidden: true**（运维/排查面，不进普通用户帮助、不占 CLI 兼容承诺，与 perf 同口径）；
//   - 复用 `clientfactory.Factory.NewClient` + `FileClient.DoJSON`（签名/隧道/自签 TLS 全复用），
//     不新造请求实现；
//   - 只读：不提供任何变更动作（建/删池仍走 Web UI 与既有 API）。

import (
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/spf13/cobra"
)

// cacheFilesResponse 是 `/api/cache/pools/{name}/files` 的响应（只取展示需要的字段）。
type cacheFilesResponse struct {
	Pool  string `json:"pool"`
	Total int    `json:"total"`
	Files []struct {
		Volume        string `json:"volume"`
		LogicalVolume string `json:"logical_volume"`
		Path          string `json:"path"`
		Size          int64  `json:"size"`
		CachedBytes   int64  `json:"cached_bytes"`
		CoverageBP    int    `json:"coverage_bp"`
		Entries       int    `json:"entries"`
		Unresolved    int    `json:"unresolved"`
		// UnresolvedReasons 是未解析条目的原因分布（服务端给出）。
		UnresolvedReasons map[string]int `json:"unresolved_reasons,omitempty"`
		// SizeLowerBound 见服务端：`size` 只是**下界**（无解析器卷上只有满窗窗口条目时，
		// 文件真实长度未知）⇒ 大小与覆盖率都必须按「≥」展示。
		SizeLowerBound bool `json:"size_lower_bound,omitempty"`
	} `json:"files"`
}

// NewCmdCache 创建隐藏的 cache 命令族。
func NewCmdCache(factory clientfactory.Factory, ios cli.IOStreams) *cobra.Command {
	cmd := &cobra.Command{
		SilenceUsage:  true,
		SilenceErrors: true,
		Use:           "cache",
		Short:         "缓存池巡检（隐藏命令）",
		Hidden:        true,
		Long: `缓存池巡检（隐藏命令，运维/排查面）。

用于核对「缓存是否按原始文件聚合」：secretdata 卷的缓存条目是密文 blob，
若解析器已装配，聚合行的 logical_volume 会是与物理卷不同的 wrapper 卷名。

使用示例:
  sclient cache pools                             # 列出池（含配置回显与「重启是否恢复」）
  sclient cache pool-create <name> --path <abs> --max-mib 512   # 建池（持久化，重启自动恢复）
  sclient cache pool-delete <name> --yes          # 删池（YAML 声明的会被拒绝）
  sclient cache files mydisk-cipher              # 按原始文件聚合列表
  sclient cache files mydisk-cipher --json        # 原始 JSON（脚本用）
  sclient cache files mydisk-cipher --limit 500
	sclient cache grid mydisk-cipher --volume mydisk --path <原始文件路径>   # 分块进度网格`,
	}
	cmd.AddCommand(newCmdCacheFiles(factory, ios))
	cmd.AddCommand(newCmdCacheGrid(factory, ios))
	cmd.AddCommand(newCmdCachePurge(factory, ios))
	cmd.AddCommand(newCmdCacheEntries(factory, ios))
	cmd.AddCommand(newCmdCacheDoctor(factory, ios))
	cmd.AddCommand(newCmdCachePools(factory, ios))
	cmd.AddCommand(newCmdCachePoolCreate(factory, ios))
	cmd.AddCommand(newCmdCachePoolDelete(factory, ios))
	return cmd
}

// validateCachePageFlags 校验 cache files/entries 的显式分页 flag：
// 负数/非正上限会改变分页语义（旧实现拼进 query 由服务端静默回落默认）。
func validateCachePageFlags(cmd *cobra.Command) error {
	offset, _ := cmd.Flags().GetInt("offset")
	if offset < 0 {
		return fmt.Errorf("--offset 不能为负数（收到 %d）", offset)
	}
	limit, _ := cmd.Flags().GetInt("limit")
	if limit <= 0 {
		return fmt.Errorf("--limit 必须大于 0（收到 %d）", limit)
	}
	return nil
}

// newCmdCacheFiles 创建 `cache files <pool>`。
func newCmdCacheFiles(factory clientfactory.Factory, ios cli.IOStreams) *cobra.Command {
	var (
		volume  string
		prefix  string
		sortKey string
		limit   int
		offset  int
		jsonOut bool
	)
	cmd := &cobra.Command{
		SilenceUsage:  true,
		SilenceErrors: true,
		Use:           "files <pool>",
		Short:         "按原始文件聚合的缓存列表（判断解析器是否已装配）",
		Args:          cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := validateCachePageFlags(cmd); err != nil {
				ios.WriteErrLine("%v", err)
				return err
			}
			svc, err := factory.NewClient(cmd)
			if err != nil {
				ios.WriteErrLine(errFmtInitClientPrint, err)
				return fmt.Errorf(errFmtInitClient, err)
			}
			path := fmt.Sprintf("/api/cache/pools/%s/files?", args[0]) + buildCacheQuery(
				[2]string{"volume", volume},
				[2]string{"prefix", prefix},
				[2]string{"sort", sortKey},
				[2]string{"limit", strconv.Itoa(limit)},
				[2]string{"offset", strconv.Itoa(offset)},
			)
			var resp cacheFilesResponse
			if derr := svc.DoJSON(cmd.Context(), "GET", path, nil, &resp); derr != nil {
				ios.WriteErrLine("读取缓存文件列表失败: %v", derr)
				return derr
			}
			if jsonOut {
				return json.NewEncoder(ios.Out).Encode(resp)
			}
			writeCacheFiles(ios, resp)
			return nil
		},
	}
	cmd.Flags().StringVar(&volume, "volume", "", "只看某个物理卷")
	cmd.Flags().StringVar(&prefix, "prefix", "", "物理路径前缀过滤")
	cmd.Flags().IntVar(&limit, "limit", 50, "返回条数（服务端上限 200）")
	cmd.Flags().IntVar(&offset, "offset", 0, "偏移（分页）")
	cmd.Flags().StringVar(&sortKey, "sort", "", "排序：coverage（覆盖率最低在前）/ size（最大在前）/ unresolved（未解析最多在前）")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "输出原始 JSON")
	return cmd
}

// buildCacheQuery 按给定顺序拼查询串（**空值不追加**，键值各自 URL 转义）。
//
// 抽成纯函数是为了让 `files` / `entries` 两个子命令共用同一实现（此前各写一遍字符串拼接，
// 新增 `sort` 时极易只改一处）；同时便于单测断言「空 sort 不进请求」这类边界。
func buildCacheQuery(pairs ...[2]string) string {
	parts := make([]string, 0, len(pairs))
	for _, kv := range pairs {
		if kv[1] == "" {
			continue
		}
		parts = append(parts, kv[0]+"="+url.QueryEscape(kv[1]))
	}
	return strings.Join(parts, "&")
}

// writeCacheFiles 打印聚合列表 + 汇总（含「是否已按原始文件聚合」的判定行）。
func writeCacheFiles(ios cli.IOStreams, resp cacheFilesResponse) {
	if len(resp.Files) == 0 {
		// 区分「池是空的」与「本页没有数据」（2026-12-04 生产实测）：
		// offset 越界时 total>0 而本页为空，说「没有缓存条目」与 total 自相矛盾，
		// 运维会误判成「缓存被清空了」。
		if resp.Total > 0 {
			ios.WriteOutLine("池 %s：本页没有数据（total=%d，offset 可能超出总数；用 --offset 0 回到首页）",
				resp.Pool, resp.Total)
			return
		}
		ios.WriteOutLine("池 %s：没有缓存条目（total=0）", resp.Pool)
		return
	}
	aggregated, unresolved := 0, 0
	reasons := map[string]int{}
	rows := make([]string, 0, len(resp.Files))
	for _, f := range resp.Files {
		if f.LogicalVolume != "" && f.LogicalVolume != f.Volume {
			aggregated++
		}
		unresolved += f.Unresolved
		for r, n := range f.UnresolvedReasons {
			reasons[r] += n
		}
		// **下界标注**：无解析器卷上只有满窗窗口条目时，服务端只能推出「文件至少多大」
		// （满窗证明不了更长的部分）⇒ 大小与覆盖率都是下界，必须显示 `≥`；否则运维会把
		// 「≥50%」误读成「精确 50%」，据此判断缓存是否完整。
		sizeText := fmt.Sprintf("%d", f.Size)
		covText := fmt.Sprintf("%.1f%%", float64(f.CoverageBP)/100)
		if f.SizeLowerBound {
			sizeText = "≥" + sizeText
			covText = "≥" + covText
		}
		rows = append(rows, fmt.Sprintf("%s:%s\t%s\t%d/%s B（%s）\t条目 %d\t未解析 %d",
			orDash(f.LogicalVolume), f.Path, orDash(f.Volume),
			f.CachedBytes, sizeText, covText, f.Entries, f.Unresolved))
	}
	sort.Strings(rows)
	ios.WriteOutLine("池 %s：total=%d（本页 %d）", resp.Pool, resp.Total, len(resp.Files))
	for _, r := range rows {
		ios.WriteOutLine("  %s", r)
	}
	// 判定行：解析器已装配 ⇒ 至少一行 logical_volume != volume。0 行即「仍是密文 blob 视图」。
	if aggregated == 0 {
		ios.WriteWarnLine("告警：本页没有任何条目映射到原始文件（logical_volume == volume）—— " +
			"密文 blob 解析器可能未装配（检查启动日志「已登记密文 blob 解析器」与卷 extra.target）")
	} else {
		ios.WriteOutLine("已聚合到原始文件：%d / %d 行（解析器生效）", aggregated, len(resp.Files))
	}
	if unresolved > 0 {
		ios.WriteWarnLine("提示：有 %d 条物理条目无法解析到原始文件（原因：%s）",
			unresolved, formatUnresolvedReasons(reasons))
		ios.WriteOutLine("  %s", unresolvedReasonHint(reasons))
	}
}

// orDash 空值显示为 "—"。
func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "—"
	}
	return s
}

// formatUnresolvedReasons 把原因分布渲染成 `not_found=43`（按原因名排序，结果确定）。
func formatUnresolvedReasons(reasons map[string]int) string {
	if len(reasons) == 0 {
		return "未知"
	}
	keys := make([]string, 0, len(reasons))
	for k := range reasons {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, reasons[k]))
	}
	return strings.Join(parts, " ")
}

// unresolvedReasonHint 按原因给出**可操作的下一步**（否则数字仍然无用）。
//
// 判读口径（与服务端 `BlobResolveError.Reason` 一一对应）：
//   - not_found：索引里没有任何文件的 chunk 名等于该 blob ⇒ 文件很可能已在远端删除（缓存残留），
//     或该 blob 是更早布局的历史遗留 ⇒ 可 `cache purge --path <前缀>` 清理；
//   - meta_missing：候选文件的 meta 读不到（容器 meta 缺失/无法解密）⇒ 先查该卷能否正常读；
//   - too_many_candidates：同层候选 > 64 ⇒ 加更长的 `--prefix` 缩小范围；
//   - ambiguous：同名 chunk 出现在多个文件 ⇒ 需要人工确认。
func unresolvedReasonHint(reasons map[string]int) string {
	switch {
	case reasons["too_many_candidates"] > 0:
		return "下一步：用更长的 --prefix 缩小范围后重查（同层候选超过上限）。"
	case reasons["meta_missing"] > 0:
		return "下一步：该卷的容器 meta 读不到，先确认卷可正常 list/read（容器 meta 缺失或无法解密）。"
	case reasons["ambiguous"] > 0:
		return "下一步：同名 chunk 命中多个文件，需人工确认归属（检查是否有重复上传）。"
	case reasons["not_found"] > 0:
		return "下一步：文件很可能已在远端删除（缓存残留）或属更早布局；确认后可 `cache purge <volume> --path <前缀> --yes` 清理。"
	default:
		return ""
	}
}
