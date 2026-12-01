// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// cache_grid.go 实现 `sclient cache grid <pool>`：按原始文件的分块进度网格（终端 ASCII 视图）。
//
// 为什么需要（2026-12-01 生产核查）：Web UI 的网格跑在浏览器里，生产机上复核「哪些区间已缓存、
// 物理落在哪个 blob」只能靠截屏或手写签名 curl；而 `sclient tunnel` 直连自签 HTTPS 会因隧道
// 内层 TLS 校验失败得到 502（实测）。本命令走 `FileClient.DoJSON`（签名/隧道/自签 TLS 全复用），
// 把 `GET /api/cache/pools/{name}/file` 的 `progressgrid.Grid` 渲染成终端网格。
//
// 只读；渲染是纯函数（`renderCacheGrid`/`renderGridRows`/`cacheRangeSummary`），便于单测。

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/spf13/cobra"
)

// 网格单元状态符号（终端 ASCII；与 pkg/progressgrid.State 一一对应）。
//
// 用**单字符**而不是 emoji/中文：等宽对齐依赖字符宽度，中文与 emoji 会破坏列对齐。
const (
	gridSymDone    = '#'
	gridSymPartial = '+'
	gridSymActive  = '>'
	gridSymPending = '.'
	gridSymFailed  = 'x'
	gridSymSkipped = '/'
	gridSymUnknown = '?'
)

// cacheGridRef 是物理落点（不携带内容）。
type cacheGridRef struct {
	Volume string `json:"volume"`
	Path   string `json:"path"`
	Offset int64  `json:"offset,omitempty"`
	Length int64  `json:"length,omitempty"`
	State  string `json:"state,omitempty"`
	Kind   string `json:"kind,omitempty"`
}

// cacheGridCell 是一个网格单元（逻辑区间 + 填充 + 状态 + 落点）。
type cacheGridCell struct {
	Index  int            `json:"index"`
	Offset int64          `json:"offset"`
	Length int64          `json:"length"`
	Filled int64          `json:"filled"`
	State  string         `json:"state"`
	Note   string         `json:"note,omitempty"`
	Refs   []cacheGridRef `json:"refs,omitempty"`
}

// cacheUnresolvedItem 是未能映射到原始文件的物理条目（原因固定类别）。
type cacheUnresolvedItem struct {
	Physical string `json:"physical"`
	Reason   string `json:"reason"`
}

// cacheGridResponse 是 `GET /api/cache/pools/{name}/file` 的响应（只取渲染需要的字段）。
type cacheGridResponse struct {
	Volume        string `json:"volume"`
	LogicalVolume string `json:"logical_volume"`
	Path          string `json:"path"`
	Size          int64  `json:"size"`
	Basis         int64  `json:"basis"`
	Grid          struct {
		Total      int64           `json:"total"`
		Basis      int64           `json:"basis"`
		Covered    int64           `json:"covered"`
		CoverageBP int             `json:"coverage_bp"`
		Truncated  bool            `json:"truncated"`
		Cells      []cacheGridCell `json:"cells"`
	} `json:"grid"`
	Unresolved []cacheUnresolvedItem `json:"unresolved,omitempty"`
}

// newCmdCacheGrid 创建 `cache grid <pool>`。
func newCmdCacheGrid(factory clientfactory.Factory, ios cli.IOStreams) *cobra.Command {
	var (
		volume        string
		filePath      string
		logicalVolume string
		basis         int64
		cols          int
		jsonOut       bool
	)
	cmd := &cobra.Command{
		SilenceUsage:  true,
		SilenceErrors: true,
		Use:           "grid <pool>",
		Short:         "单文件分块进度网格（按原始文件；终端 ASCII）",
		Args:          cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if volume == "" || filePath == "" {
				ios.WriteErrLine("必须指定 --volume 与 --path（可用 `sclient cache files <pool> --json` 取值）")
				return fmt.Errorf("缺少 --volume/--path")
			}
			svc, err := factory.NewClient(cmd)
			if err != nil {
				ios.WriteErrLine(errFmtInitClientPrint, err)
				return fmt.Errorf(errFmtInitClient, err)
			}
			path := "/api/cache/pools/" + args[0] + "/file?volume=" + urlQueryEscape(volume) +
				"&path=" + urlQueryEscape(filePath)
			if logicalVolume != "" {
				path += "&logical_volume=" + urlQueryEscape(logicalVolume)
			}
			if basis > 0 {
				path += fmt.Sprintf("&basis=%d", basis)
			}
			var resp cacheGridResponse
			if derr := svc.DoJSON(cmd.Context(), "GET", path, nil, &resp); derr != nil {
				ios.WriteErrLine("读取分块网格失败: %v", derr)
				return derr
			}
			if jsonOut {
				return json.NewEncoder(ios.Out).Encode(resp)
			}
			for _, line := range renderCacheGrid(resp, cols) {
				ios.WriteOutLine("%s", line)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&volume, "volume", "", "物理卷名（必填）")
	cmd.Flags().StringVar(&filePath, "path", "", "原始文件路径（必填）")
	cmd.Flags().StringVar(&logicalVolume, "logical-volume", "", "逻辑（wrapper）卷名（消歧，可选）")
	cmd.Flags().Int64Var(&basis, "basis", 0, "单元字节数（默认服务端 4 MiB）")
	cmd.Flags().IntVar(&cols, "cols", 64, "每行格数（按终端宽度调整）")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "输出原始 JSON")
	return cmd
}

// urlQueryEscape 做最小查询参数转义（只保留 RFC3986 unreserved）。
//
// 不引 net/url 是为了让 sclient 侧保持极简且行为确定（编码规则显式可见、可单测）。
func urlQueryEscape(s string) string {
	var b strings.Builder
	b.Grow(len(s) + len(s)/4)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isUnreservedQueryByte(c) {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}

// isUnreservedQueryByte 报告字节可否原样出现在查询参数值里。
func isUnreservedQueryByte(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	case c == '-' || c == '_' || c == '.' || c == '~':
		return true
	default:
		return false
	}
}

// gridSymbol 返回单元状态的单字符符号（未知状态回落 '?'，绝不静默丢弃）。
func gridSymbol(state string) byte {
	switch state {
	case "done":
		return gridSymDone
	case "partial":
		return gridSymPartial
	case "active":
		return gridSymActive
	case "pending":
		return gridSymPending
	case "failed":
		return gridSymFailed
	case "skipped":
		return gridSymSkipped
	default:
		return gridSymUnknown
	}
}

// gridLegendLine 返回图例行（符号 → 中文；顺序固定，便于逐次对比）。
func gridLegendLine() string {
	const seps = "  "
	return fmt.Sprintf("%c=已完成%s%c=已完成未填满%s%c=进行中%s%c=等待%s%c=失败%s%c=跳过%s%c=未知",
		gridSymDone, seps, gridSymPartial, seps, gridSymActive, seps, gridSymPending, seps,
		gridSymFailed, seps, gridSymSkipped, seps, gridSymUnknown)
}

// renderCacheGrid 把网格渲染为多行文本（标题 + 汇总 + 图例 + 网格 + 已缓存区间 + 未解析）。
func renderCacheGrid(resp cacheGridResponse, cols int) []string {
	width := cols
	if width <= 0 {
		width = 64
	}
	g := resp.Grid
	out := []string{
		orDash(resp.LogicalVolume) + ":" + resp.Path,
		fmt.Sprintf("size=%s  basis=%s  cells=%d  coverage=%.1f%%  covered=%s",
			humanBytes(resp.Size), humanBytes(g.Basis), len(g.Cells),
			float64(g.CoverageBP)/100, humanBytes(g.Covered)),
	}
	if g.Truncated {
		out = append(out, "（单元数超上限：basis 已被服务端自动放大）")
	}
	out = append(out, gridLegendLine())
	out = append(out, renderGridRows(g.Cells, width)...)
	if summary := cacheRangeSummary(g.Cells); summary != "" {
		out = append(out, "已缓存区间："+summary)
	}
	if len(resp.Unresolved) > 0 {
		out = append(out, fmt.Sprintf("未解析条目（%d）：", len(resp.Unresolved)))
		for _, u := range resp.Unresolved {
			out = append(out, "  "+u.Physical+" — "+u.Reason)
		}
	}
	return out
}

// renderGridRows 按 cols 折行输出网格；每行前缀是该行首格的逻辑偏移（便于定位）。
func renderGridRows(cells []cacheGridCell, cols int) []string {
	if len(cells) == 0 || cols <= 0 {
		return nil
	}
	rows := make([]string, 0, (len(cells)+cols-1)/cols)
	for start := 0; start < len(cells); start += cols {
		end := min(start+cols, len(cells))
		var b strings.Builder
		fmt.Fprintf(&b, "%9s  ", humanBytes(cells[start].Offset))
		for i := start; i < end; i++ {
			b.WriteByte(gridSymbol(cells[i].State))
		}
		rows = append(rows, b.String())
	}
	return rows
}

// cacheRangeSummary 汇总「已缓存区间」（相邻有填充的格合并），最多展示 6 段。
func cacheRangeSummary(cells []cacheGridCell) string {
	const maxShown = 6
	type span struct{ start, end int64 }
	var merged []span
	for _, c := range cells {
		if c.Filled <= 0 {
			continue
		}
		if n := len(merged); n > 0 && merged[n-1].end == c.Offset {
			merged[n-1].end = c.Offset + c.Length
			continue
		}
		merged = append(merged, span{start: c.Offset, end: c.Offset + c.Length})
	}
	if len(merged) == 0 {
		return ""
	}
	sort.Slice(merged, func(i, j int) bool { return merged[i].start < merged[j].start })
	parts := make([]string, 0, maxShown+1)
	for i, r := range merged {
		if i >= maxShown {
			parts = append(parts, fmt.Sprintf("…共 %d 段", len(merged)))
			break
		}
		parts = append(parts, humanBytes(r.start)+"–"+humanBytes(r.end))
	}
	return strings.Join(parts, "，")
}

// humanBytes 二进制档人类可读字节（与 Web UI 的 pgBytes 同口径）。
func humanBytes(n int64) string {
	if n <= 0 {
		return "0 B"
	}
	units := []string{"B", "KiB", "MiB", "GiB", "TiB"}
	v := float64(n)
	i := 0
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}
