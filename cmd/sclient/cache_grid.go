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
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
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
// cacheGridSpan 是服务端给出的**权威已缓存逻辑区间**（[Start,End)，升序不重叠）。
//
// 优先于客户端按 cells 推断：`filled` 只有字节数（丢失位置），`refs.offset` 是物理内
// 偏移（与逻辑坐标不同坐标系）⇒ 客户端自行拼接必然错位。
type cacheGridSpan struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`
}

// cacheGridRef 是物理落点。**Offset 是物理内偏移**（不是逻辑坐标），不可用于推算
// 「已缓存的逻辑区间」——那由服务端 `grid.spans` 给出。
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
		Spans      []cacheGridSpan `json:"spans,omitempty"`
	} `json:"grid"`
	Unresolved []cacheUnresolvedItem `json:"unresolved,omitempty"`
}

// newCmdCacheGrid 创建 `cache grid <pool>`。
func newCmdCacheGrid(factory clientfactory.Factory, ios cli.IOStreams) *cobra.Command {
	opts := &cacheGridOpts{}
	cmd := &cobra.Command{
		SilenceUsage:  true,
		SilenceErrors: true,
		Use:           "grid <pool>",
		Short:         "单文件分块进度网格（按原始文件；终端 ASCII）",
		Args:          cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runCacheGrid(cmd, args[0], factory, ios, opts)
		},
	}
	cmd.Flags().StringVar(&opts.volume, "volume", "", "物理卷名（必填）")
	cmd.Flags().StringVar(&opts.filePath, "path", "", "原始文件路径（必填）")
	cmd.Flags().StringVar(&opts.logicalVolume, "logical-volume", "", "逻辑（wrapper）卷名（消歧，可选）")
	cmd.Flags().Int64Var(&opts.basis, "basis", 0, "单元字节数（默认服务端 4 MiB）")
	cmd.Flags().IntVar(&opts.cols, "cols", 64, "每行格数（按终端宽度调整）")
	cmd.Flags().BoolVar(&opts.jsonOut, "json", false, "输出原始 JSON")
	cmd.Flags().BoolVar(&opts.watch, "watch", false, "持续刷新（转存/下载进行中观察进度；Ctrl-C 退出）")
	cmd.Flags().DurationVar(&opts.interval, "interval", 5*time.Second, "--watch 的刷新间隔")
	cmd.Flags().BoolVar(&opts.missingOnly, "missing-only", false, "只显示未缓存区间（隐藏「已缓存区间」摘要）")
	cmd.Flags().Int64Var(&opts.missingMin, "missing-min", 4<<20, "「未缓存区间」的最小长度（默认 4 MiB，过滤碎片空洞）")
	return cmd
}

// cacheGridOpts 是 grid 子命令的参数集合（避免 RunE 内长参数列表与嵌套分支）。
type cacheGridOpts struct {
	volume        string
	filePath      string
	logicalVolume string
	basis         int64
	cols          int
	jsonOut       bool
	watch         bool
	interval      time.Duration
	missingOnly   bool
	missingMin    int64
}

// runCacheGrid 执行一次（或 --watch 循环）网格拉取与渲染。
func runCacheGrid(cmd *cobra.Command, pool string, factory clientfactory.Factory, ios cli.IOStreams, o *cacheGridOpts) error {
	if o.volume == "" || o.filePath == "" {
		ios.WriteErrLine("必须指定 --volume 与 --path（可用 `sclient cache files <pool> --json` 取值）")
		return fmt.Errorf("缺少 --volume/--path")
	}
	svc, err := factory.NewClient(cmd)
	if err != nil {
		ios.WriteErrLine(errFmtInitClientPrint, err)
		return fmt.Errorf(errFmtInitClient, err)
	}
	path := cacheGridAPIPath(pool, o)
	if o.watch {
		return watchCacheGrid(cmd, svc, ios, path, o.cols, o.interval, cacheGridRenderOpts{
			missingOnly: o.missingOnly, missingMin: o.missingMin,
		})
	}
	var resp cacheGridResponse
	if derr := svc.DoJSON(cmd.Context(), "GET", path, nil, &resp); derr != nil {
		ios.WriteErrLine("读取分块网格失败: %v", derr)
		return derr
	}
	if o.jsonOut {
		return json.NewEncoder(ios.Out).Encode(resp)
	}
	for _, line := range renderCacheGrid(resp, o.cols, cacheGridRenderOpts{
		missingOnly: o.missingOnly, missingMin: o.missingMin,
	}) {
		ios.WriteOutLine("%s", line)
	}
	return nil
}

// cacheGridAPIPath 拼装 GET /api/cache/pools/{pool}/file 的路径（参数一律转义）。
func cacheGridAPIPath(pool string, o *cacheGridOpts) string {
	path := "/api/cache/pools/" + pool + "/file?volume=" + urlQueryEscape(o.volume) +
		"&path=" + urlQueryEscape(o.filePath)
	if o.logicalVolume != "" {
		path += "&logical_volume=" + urlQueryEscape(o.logicalVolume)
	}
	if o.basis > 0 {
		path += fmt.Sprintf("&basis=%d", o.basis)
	}
	return path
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
func renderCacheGrid(resp cacheGridResponse, cols int, opts ...cacheGridRenderOpts) []string {
	var o cacheGridRenderOpts
	if len(opts) > 0 {
		o = opts[0]
	}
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
	if o.missingOnly {
		out = append(out, fmt.Sprintf("未缓存单元：%d / %d（只显示缺失）", gridHoleSummary(g.Cells), len(g.Cells)))
	}
	out = append(out, gridLegendLine())
	out = append(out, renderGridRows(g.Cells, width)...)
	if summary := cacheRangeSummary(g.Cells, g.Spans); summary != "" && !o.missingOnly {
		out = append(out, "已缓存区间："+summary)
	}
	if summary, n := missingRangeSummary(g.Cells, o.missingMin, g.Spans); n > 0 {
		out = append(out, fmt.Sprintf("未缓存区间（≥%s，共 %d 段）：%s", humanBytes(o.missingMin), n, summary))
	}
	if len(resp.Unresolved) > 0 {
		out = append(out, fmt.Sprintf("未解析条目（%d）：", len(resp.Unresolved)))
		for _, u := range resp.Unresolved {
			out = append(out, "  "+u.Physical+" — "+u.Reason)
		}
	}
	return out
}

// missingRangeSummary 汇总「未缓存区间」（只列出 ≥ minBytes 的连续段；最多 8 段）。
//
// 为什么要有最小长度：碎片化的缓存（例如反复随机读）会产生大量零散空洞，逐段列出无法阅读；
// 过滤后剩下的才是「值得补预热/补下载」的大段缺失。
func missingRangeSummary(cells []cacheGridCell, minBytes int64, spans ...[]cacheGridSpan) (string, int) {
	const maxShown = 8
	if minBytes < 0 {
		minBytes = 0
	}
	merged := mergeGridSpans(cells, false)
	// **减去已缓存的精确字节段**：整格口径的「未缓存」会与「已缓存」
	// （`mergeCachedByteSpans`，按 refs / 前缀填充）重叠（生产实测：已缓存 0–5 MiB，
	// 未缓存却从 4 MiB 起）。两列表必须互补，否则用户无法判断该不该补读。
	holes := authoritativeSpans(spans)
	if holes == nil {
		holes = mergeCachedByteSpans(cells)
	}
	merged = subtractSpans(merged, holes)
	kept := make([]gridSpan, 0, len(merged))
	for _, sp := range merged {
		if sp.end-sp.start >= minBytes {
			kept = append(kept, sp)
		}
	}
	if len(kept) == 0 {
		return "", 0
	}
	parts := make([]string, 0, maxShown+1)
	for i, sp := range kept {
		if i >= maxShown {
			parts = append(parts, fmt.Sprintf("…共 %d 段", len(kept)))
			break
		}
		parts = append(parts, humanBytes(sp.start)+"–"+humanBytes(sp.end)+
			fmt.Sprintf("（%s）", humanBytes(sp.end-sp.start)))
	}
	return strings.Join(parts, "，"), len(kept)
}

// subtractSpans 从 spans 中减去 holes 覆盖的部分（两段输入都需按 start 升序、段内不重叠）。
//
// 用途：把「整格口径的未缓存区间」与「精确的已缓存字节区间」对齐成互补的两份列表。
func subtractSpans(spans, holes []gridSpan) []gridSpan {
	if len(holes) == 0 {
		return spans
	}
	out := make([]gridSpan, 0, len(spans))
	for _, sp := range spans {
		out = append(out, subtractOneSpan(sp, holes)...)
	}
	return out
}

// subtractOneSpan 从单个区间里减掉全部 holes，返回剩余片段（升序，可能为空）。
func subtractOneSpan(sp gridSpan, holes []gridSpan) []gridSpan {
	var out []gridSpan
	cur := sp
	for _, h := range holes {
		if h.end <= cur.start || h.start >= cur.end {
			continue
		}
		if h.start > cur.start {
			out = append(out, gridSpan{start: cur.start, end: h.start})
		}
		if h.end >= cur.end {
			return out // 本段已被完全覆盖
		}
		cur = gridSpan{start: h.end, end: cur.end}
	}
	return append(out, cur)
}

// gridHoleSummary 返回「未缓存单元数 / 总单元数」的简短统计（用于 --missing-only 抬头）。
func gridHoleSummary(cells []cacheGridCell) (holes int) {
	for _, c := range cells {
		if c.Filled < c.Length {
			holes++
		}
	}
	return holes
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

// cacheGridRenderOpts 是渲染选项（--missing-only / --missing-min）。
type cacheGridRenderOpts struct {
	missingOnly bool
	missingMin  int64
}

// gridSpan 是逻辑区间 [start,end)。
type gridSpan struct{ start, end int64 }

// mergeGridSpans 合并相邻/重叠区间（输入按 offset 升序）。cached=true 取有填充的格，false 取空格。
func mergeGridSpans(cells []cacheGridCell, cached bool) []gridSpan {
	var merged []gridSpan
	for _, c := range cells {
		if cached && c.Filled <= 0 {
			continue
		}
		if !cached && c.Filled >= c.Length {
			continue
		}
		if n := len(merged); n > 0 && merged[n-1].end >= c.Offset {
			if end := c.Offset + c.Length; end > merged[n-1].end {
				merged[n-1].end = end
			}
			continue
		}
		merged = append(merged, gridSpan{start: c.Offset, end: c.Offset + c.Length})
	}
	return merged
}

// authoritativeSpans 把服务端给的权威区间转成 gridSpan（空/未提供 ⇒ nil，调用方回退推断）。
func authoritativeSpans(spans [][]cacheGridSpan) []gridSpan {
	if len(spans) == 0 || len(spans[0]) == 0 {
		return nil
	}
	out := make([]gridSpan, 0, len(spans[0]))
	for _, sp := range spans[0] {
		if sp.End > sp.Start {
			out = append(out, gridSpan{start: sp.Start, end: sp.End})
		}
	}
	return mergeGridSpansList(out)
}

// mergeCachedByteSpans 把「已缓存的实际字节段」合并成升序区间，供「已缓存区间」摘要使用。
//
// 与 `mergeGridSpans(cells, true)`（按**整格**合并）的区别：这里只取真正有数据的字节。
// 每格的数据位置优先用 `Refs`（服务端按物理片段登记的逻辑区间，最精确）；无 refs 时按
// 「格内前缀已填 filled 字节」保守近似（blocklet/窗口写入都是从格起点前向填充）。
func mergeCachedByteSpans(cells []cacheGridCell) []gridSpan {
	var spans []gridSpan
	for _, c := range cells {
		spans = append(spans, cellCachedSpans(c)...)
	}
	return mergeGridSpansList(spans)
}

// cellCachedSpans 返回**单个格**内实际有数据的字节区间（无数据返回 nil）。
//
// 只作**兜底近似**（服务端未给权威 `grid.spans` 时）：按「格前缀已填 filled 字节」。
// **不使用 cell.refs**：其 `offset` 是**物理内偏移**（服务端 `progressgrid.Ref` 语义），
// 与逻辑坐标不是同一坐标系 ⇒ 当逻辑偏移会算出完全错误的区间（生产实测会飘到 99 MiB）。
// 位置精确性只能来自服务端 `grid.spans`（见 authoritativeSpans）。
func cellCachedSpans(c cacheGridCell) []gridSpan {
	if c.Length <= 0 {
		return nil
	}
	filled := min(c.Filled, c.Length)
	if filled <= 0 {
		return nil
	}
	return []gridSpan{{start: c.Offset, end: c.Offset + filled}}
}

// mergeGridSpansList 合并已按 start 升序的重叠/相邻区间（输入未排序时会先排序）。
func mergeGridSpansList(spans []gridSpan) []gridSpan {
	if len(spans) <= 1 {
		return spans
	}
	sort.Slice(spans, func(i, j int) bool {
		if spans[i].start != spans[j].start {
			return spans[i].start < spans[j].start
		}
		return spans[i].end < spans[j].end
	})
	out := spans[:1]
	for _, s := range spans[1:] {
		last := &out[len(out)-1]
		if s.start <= last.end { // 相邻或重叠 ⇒ 合并
			if s.end > last.end {
				last.end = s.end
			}
			continue
		}
		out = append(out, s)
	}
	return out
}

// cacheRangeSummary 汇总「已缓存区间」（相邻有填充的**实际字节段**合并），最多展示 6 段。
//
// **精确性要求**：部分填充的格（filled < length）只能报告实际填充的那一段，不能把整格
// 算成已缓存——否则「已缓存区间」会与「未缓存区间」自相矛盾（生产实测：一格只落下 1 个
// 256 KiB blocklet，却把整段 604–804 MiB 报成已缓存，同时未缓存列表又列出 616–624 MiB）。
// 填充位置由 `Refs` 决定：有 refs 时按其区间（格内相对偏移 + 长度）精确合并；无 refs
// （旧响应/物理落点未登记）时退回「格前缀已填 filled 字节」的保守近似。
func cacheRangeSummary(cells []cacheGridCell, spans ...[]cacheGridSpan) string {
	const maxShown = 6
	merged := authoritativeSpans(spans)
	if merged == nil {
		merged = mergeCachedByteSpans(cells)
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

// watchCacheGrid 按 interval 持续拉取并重绘网格（Ctrl-C 退出）。
//
// 终端重绘用 ANSI「回到左上 + 清屏到末尾」（`\x1b[H\x1b[J`）：比逐行覆盖稳定，且不依赖
// 终端尺寸查询；非 TTY（重定向到文件）时退化为**追加**输出并附时间戳，避免把历史刷掉。
// 所有拉取都带 cmd.Context() ⇒ Ctrl-C 立即中断在途请求（不会卡在 sleep 或 socket 上）。
func watchCacheGrid(cmd *cobra.Command, svc *client.FileClient, ios cli.IOStreams, path string, cols int, interval time.Duration, renderOpts ...cacheGridRenderOpts) error {
	if interval <= 0 {
		interval = 5 * time.Second
	}
	tty := isTerminalWriter(ios.Out)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		var resp cacheGridResponse
		if derr := svc.DoJSON(cmd.Context(), "GET", path, nil, &resp); derr != nil {
			// 单次失败不终止 watch（网络抖动/服务重启常见）：报一行并继续下一轮。
			ios.WriteWarnLine("刷新失败（%s 后重试）：%v", interval, derr)
		} else {
			lines := renderCacheGrid(resp, cols, renderOpts...)
			if tty {
				fmt.Fprint(ios.Out, "\x1b[H\x1b[J") // 回到左上角 + 清屏
			} else {
				lines = append([]string{"[" + time.Now().Format("15:04:05") + "]"}, lines...)
			}
			for _, line := range lines {
				ios.WriteOutLine("%s", line)
			}
			if tty {
				ios.WriteOutLine("（每 %s 刷新；Ctrl-C 退出）", interval)
			}
		}
		select {
		case <-cmd.Context().Done():
			return nil
		case <-ticker.C:
		}
	}
}

// isTerminalWriter 报告输出是否为终端（决定「清屏重绘」还是「追加输出」）。
//
// 跨平台实现：用标准库 `os.File.Stat()` 的 `ModeCharDevice` 判定（Windows 控制台与
// Unix tty 都成立）；非 `*os.File`（测试用 bytes.Buffer）恒 false ⇒ 走追加分支，可断言。
func isTerminalWriter(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}
