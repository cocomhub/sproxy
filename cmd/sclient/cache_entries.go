// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// cache_entries.go 实现 `sclient cache entries <pool>`（隐藏运维命令）：
// 列出池内**物理条目**（卷/路径/大小/状态/存储盘/最近访问/窗口标记）。
//
// 与 `cache files` 的分工：files 是「按原始文件聚合」，entries 是**未聚合的物理条目**——
// 排查「某条缓存为何存在/为何不能淘汰（awaiting_upload）/落在哪块盘」必须看这一层。
// 数据源 `GET /api/cache/pools/{name}/entries`（支持 volume/state/prefix 过滤 + 分页）。

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/units/sizex"
	"github.com/spf13/cobra"
)

// cacheEntryItem 是条目列举的单项（与服务端 `cacheEntryView` 同构）。
type cacheEntryItem struct {
	Volume      string `json:"volume"`
	Path        string `json:"path"`
	Owner       string `json:"owner"`
	Size        int64  `json:"size"`
	State       string `json:"state"`
	Storage     int    `json:"storage"`
	AccessAt    int64  `json:"access_at"`
	RemoteMTime int64  `json:"remote_mtime,omitempty"`
	LocalHash   string `json:"local_hash,omitempty"`
	WindowPart  bool   `json:"window_part,omitempty"`
	Window      *int   `json:"window,omitempty"`
	PartOff     *int64 `json:"part_off,omitempty"`
	PartEnd     *int64 `json:"part_end,omitempty"`
}

// cacheEntriesResp 是条目列举响应。
type cacheEntriesResp struct {
	Pool    string           `json:"pool"`
	Total   int              `json:"total"`
	Offset  int              `json:"offset"`
	Limit   int              `json:"limit"`
	Entries []cacheEntryItem `json:"entries"`
}

// newCmdCacheEntries 创建 `cache entries <pool>`。
func newCmdCacheEntries(factory clientfactory.Factory, ios cli.IOStreams) *cobra.Command {
	var (
		volume  string
		state   string
		prefix  string
		sortKey string
		limit   int
		offset  int
		jsonOut bool
	)
	cmd := &cobra.Command{
		SilenceUsage:  true,
		SilenceErrors: true,
		Use:           "entries <pool>",
		Short:         "列出池内物理条目（未按原始文件聚合）",
		Long: `列出池内的**物理缓存条目**（区别于 cache files 的按原始文件聚合视图）。

用途：排查某条缓存为何存在、为何不可淘汰（awaiting_upload = 尚未补传远端的唯一副本）、
落在哪块存储盘、是否窗口部分条目。

使用示例:
  sclient cache entries mydisk-cipher
  sclient cache entries mydisk-cipher --state awaiting_upload
  sclient cache entries mydisk-cipher --volume mydisk --prefix s/pEvN --limit 200 --json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			svc, err := factory.NewClient(cmd)
			if err != nil {
				ios.WriteErrLine(errFmtInitClientPrint, err)
				return fmt.Errorf(errFmtInitClient, err)
			}
			path := fmt.Sprintf("/api/cache/pools/%s/entries?", args[0]) + buildCacheQuery(
				[2]string{"volume", volume},
				[2]string{"state", state},
				[2]string{"prefix", trimSlash(prefix)},
				[2]string{"sort", sortKey},
				[2]string{"limit", strconv.Itoa(limit)},
				[2]string{"offset", strconv.Itoa(offset)},
			)
			var resp cacheEntriesResp
			if derr := svc.DoJSON(cmd.Context(), "GET", path, nil, &resp); derr != nil {
				ios.WriteErrLine("读取缓存条目失败: %v", derr)
				return derr
			}
			if jsonOut {
				return json.NewEncoder(ios.Out).Encode(resp)
			}
			for _, line := range renderCacheEntries(resp) {
				ios.WriteOutLine("%s", line)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&volume, "volume", "", "只看某个物理卷")
	cmd.Flags().StringVar(&state, "state", "", "只看某状态（clean/awaiting_upload/unverified）")
	cmd.Flags().StringVar(&prefix, "prefix", "", "物理路径前缀过滤")
	cmd.Flags().IntVar(&limit, "limit", 50, "返回条数（服务端上限 200）")
	cmd.Flags().StringVar(&sortKey, "sort", "", "排序：access（最久未访问在前）/ size（最大在前）/ state（待处置在前）")
	cmd.Flags().IntVar(&offset, "offset", 0, "偏移（分页）")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "输出原始 JSON")
	return cmd
}

// cacheWindowRangeText 返回窗口区间文案：`w3 [12.0 MiB,16.0 MiB)`（字段缺失时标注 unknown）。
func cacheWindowRangeText(it cacheEntryItem) string {
	if it.Window == nil || it.PartOff == nil || it.PartEnd == nil {
		return "（区间未知）"
	}
	return fmt.Sprintf("w%d [%s,%s)", *it.Window, sizex.FormatHuman(*it.PartOff), sizex.FormatHuman(*it.PartEnd))
}

// renderCacheEntries 渲染条目列表（按 卷/路径 排序 + 状态统计抬头）。
func renderCacheEntries(resp cacheEntriesResp) []string {
	out := []string{fmt.Sprintf("池 %s：total=%d（本页 %d，offset=%d）", resp.Pool, resp.Total, len(resp.Entries), resp.Offset)}
	if len(resp.Entries) == 0 {
		// 同 cache files：total>0 且本页为空 = 翻页越界，不是「没有匹配」。
		if resp.Total > 0 {
			return append(out, fmt.Sprintf("  （本页没有数据：total=%d，offset=%d 可能超出总数；用 --offset 0 回到首页）",
				resp.Total, resp.Offset))
		}
		return append(out, "  （没有匹配的缓存条目）")
	}
	items := append([]cacheEntryItem(nil), resp.Entries...)
	sort.Slice(items, func(i, j int) bool {
		if items[i].Volume != items[j].Volume {
			return items[i].Volume < items[j].Volume
		}
		return items[i].Path < items[j].Path
	})
	byState := map[string]int{}
	var bytes int64
	for _, it := range items {
		byState[it.State]++
		bytes += it.Size
		kind := "整块"
		if it.WindowPart {
			// 窗口条目必须带上**区间**：否则同一 blob 的多个窗口在列表里完全一样
			// （生产实测无法判断是否重复/错位）。
			kind = "窗口 " + cacheWindowRangeText(it)
		}
		out = append(out, fmt.Sprintf("  %s:%s  %s · %s · disk#%d · %s", orDash(it.Volume), it.Path,
			sizex.FormatHuman(it.Size), orDash(it.State), it.Storage, kind))
	}
	states := make([]string, 0, len(byState))
	for st, n := range byState {
		states = append(states, fmt.Sprintf("%s=%d", st, n))
	}
	sort.Strings(states)
	out = append(out, fmt.Sprintf("本页合计：%d 条 · %s · %s", len(items), sizex.FormatHuman(bytes), strings.Join(states, " ")))
	if byState["awaiting_upload"] > 0 {
		out = append(out, fmt.Sprintf("注意：本页有 %d 条 awaiting_upload（尚未补传远端的唯一副本，不可淘汰）", byState["awaiting_upload"]))
	}
	return out
}
